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

	eresultOK      = 1
	eresultTimeout = 16
	// detailTimeout is EPurchaseResultDetail.Timeout: Steam itself doesn't
	// know how the purchase ended.
	detailTimeout = 4

	redeemMinCall = 5 * time.Second
)

// redeemBudget covers the logon and the call. It stays under core's 45 s
// redeem timeout, so a code is never sent after core gave up on it.
var redeemBudget = 40 * time.Second

func runRedeem(ctx context.Context, req request) error {
	if req.Key == "" {
		return fmt.Errorf("key is missing")
	}
	start := time.Now()
	cm, err := dialCM(ctx, req.RefreshToken)
	if err != nil {
		return err
	}
	defer cm.Close()
	left := redeemBudget - time.Since(start)
	if left < redeemMinCall {
		return fmt.Errorf("Steam took too long to log on; the code wasn't sent")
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
// "unconfirmed" when nothing says whether the code was used up. Steam can
// send the refusal under a failed reply header, so the body counts first.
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
	detail := m.Int(1)
	switch {
	case detail == detailTimeout || eresult == eresultTimeout:
		return map[string]any{"outcome": "unconfirmed"}, nil
	case detail != 0:
		return map[string]any{"outcome": "refused", "detail": detail, "message": string(receipt.Bytes(14))}, nil
	case eresult != eresultOK:
		return nil, callErr("Steam store", callError)
	case receipt.Int(3) != eresultOK: // purchase_status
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
