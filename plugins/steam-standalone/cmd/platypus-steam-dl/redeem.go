// Key redemption (redeem.submit, protocol 1.7, issue #202): one
// Store.RegisterCDKey#1 call on the authenticated CM session, the service
// form of ClientRegisterKey. Field numbers from SteamDatabase/Protobufs
// steammessages_store.steamclient.proto; reading the verdict from the
// receipt follows ArchiSteamFarm. The code arrives on stdin like the token
// and is never logged or put in an error.
package main

import (
	"context"
	"errors"
	"fmt"
	"time"

	"platypus/internal/depot"
	"platypus/internal/steamcm"
)

const (
	registerCDKey = "Store.RegisterCDKey#1"

	// EResults, also used by the receipt's purchase_status.
	eresultOK        = 1
	eresultTimeout   = 16
	eresultPending   = 22
	eresultRateLimit = 84
	// EPurchaseResultDetails; the first two leave the outcome open.
	detailTimeout           = 4
	detailDelayedCompletion = 66
	detailRateLimited       = 53

	redeemMinCall = 5 * time.Second
)

// redeemBudget covers the logon and the call. With the 10 s a stalled socket
// write can add, it stays under core's 45 s redeem timeout, so the user gets
// the verdict (or "check your library") instead of core's timeout.
var redeemBudget = 30 * time.Second

func runRedeem(ctx context.Context, req request) error {
	if req.Key == "" {
		return fmt.Errorf("key is missing")
	}
	start := time.Now()
	dialCtx, cancel := context.WithTimeout(ctx, redeemBudget-redeemMinCall)
	defer cancel()
	cm, err := dialCM(dialCtx, req.RefreshToken)
	if err != nil {
		if ce, ok := err.(cmErr); ok && ce.auth {
			return err
		}
		emit(map[string]any{"type": "result", "outcome": "not-sent", "reason": err.Error()})
		return nil
	}
	defer cm.Close()
	left := redeemBudget - time.Since(start)
	if left < redeemMinCall {
		emit(map[string]any{"type": "result", "outcome": "not-sent", "reason": "the logon took too long"})
		return nil
	}
	e := &depot.Enc{}
	e.Str(1, req.Key)
	e.Varint(3, 1) // is_request_from_client
	body, err := cm.Call(registerCDKey, e.Bytes(), left)
	res, err := redeemVerdict(body, err)
	if err != nil {
		return err
	}
	res["type"] = "result"
	emit(res)
	return nil
}

// redeemVerdict reads the reply: "granted" with the titles, "refused" with
// Steam's EPurchaseResultDetail (and its own message, when it sends one), or
// "unconfirmed" when the code may have been used up. Steam can send a refusal
// under a failed reply header, so a detail in the body wins over a login or
// rate-limit header. A timeout, or a receipt that says pending or bought next
// to a refusal, stays unconfirmed.
func redeemVerdict(body []byte, callError error) (map[string]any, error) {
	eresult := eresultOK
	if callError != nil {
		var ce *steamcm.CMError
		if !errors.As(callError, &ce) || ce.EResult == 0 {
			return map[string]any{"outcome": "unconfirmed"}, nil
		}
		eresult, body = ce.EResult, ce.Body
	}
	// A body that doesn't decode reads as an empty one: no verdict.
	m, _ := depot.Decode(body)
	receipt, _ := depot.Decode(m.Bytes(2))
	detail, status := int32(m.Int(1)), receipt.Int(3)
	granted := detail == 0 && eresult == eresultOK && status == eresultOK
	open := detail == detailTimeout || detail == detailDelayedCompletion || eresult == eresultTimeout ||
		status == eresultOK || status == eresultPending || status == eresultTimeout
	switch {
	case granted:
	case open:
		return map[string]any{"outcome": "unconfirmed"}, nil
	case detail != 0:
		return map[string]any{"outcome": "refused", "detail": detail, "message": string(receipt.Bytes(14))}, nil
	case eresult == eresultRateLimit:
		return map[string]any{"outcome": "refused", "detail": detailRateLimited}, nil
	default:
		if ce, ok := callErr("Steam store", callError).(cmErr); ok && ce.auth {
			return nil, ce
		}
		return map[string]any{"outcome": "unconfirmed"}, nil
	}
	titles := []string{}
	for _, raw := range receipt.AllBytes(18) {
		item, _ := depot.Decode(raw)
		if name := string(item.Bytes(3)); name != "" {
			titles = append(titles, name)
		}
	}
	return map[string]any{"outcome": "granted", "titles": titles}, nil
}
