package main

import (
	"context"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"platypus/internal/depot"
	"platypus/internal/steamcm"
	"platypus/internal/steamcm/steamcmtest"
)

// A logon that eats the time budget must not send the code: core has given
// up by then, and the user would redeem it without being told.
func TestRedeemSlowLogonNeverSendsTheCode(t *testing.T) {
	f := useSocialFake(t, steamcmtest.Config{LogonDelay: 3 * time.Second})
	old := redeemBudget
	redeemBudget = redeemMinCall + 100*time.Millisecond
	t.Cleanup(func() { redeemBudget = old })
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout := os.Stdout
	t.Cleanup(func() { os.Stdout = stdout; w.Close(); r.Close() })
	os.Stdout = w
	start := time.Now()
	err = runRedeem(context.Background(), request{RefreshToken: testToken(testSelfID), Key: "FAKE-CODE"})
	took := time.Since(start)
	os.Stdout = stdout
	w.Close()
	out, _ := io.ReadAll(r)
	if err != nil || !strings.Contains(string(out), `"outcome":"not-sent"`) {
		t.Fatalf("out = %s, err = %v; want not-sent", out, err)
	}
	if took > 2*time.Second {
		t.Fatalf("the logon ran %v past its budget", took)
	}
	for _, ev := range f.Events() {
		if strings.Contains(ev, registerCDKey) {
			t.Fatalf("the code was sent anyway: %v", f.Events())
		}
	}
}

// The replies the fake CM tests don't reach. Steam may have used the code up
// whenever the receipt says pending or bought, whatever the detail says.
func TestRedeemVerdict(t *testing.T) {
	reply := func(detail, status uint64) []byte {
		r := &depot.Enc{}
		r.Varint(3, status)
		e := &depot.Enc{}
		e.Varint(1, detail)
		e.BytesField(2, r.Bytes())
		return e.Bytes()
	}
	failed := func(eresult int, body []byte) error {
		return &steamcm.CMError{Msg: "failed", EResult: eresult, Auth: eresult == 27, Body: body}
	}
	cases := []struct {
		name string
		body []byte
		err  error
		want string
	}{
		{"bought", reply(0, 1), nil, "granted"},
		{"refused", reply(14, 2), nil, "refused"},
		{"delayed completion", reply(66, 2), nil, "unconfirmed"},
		{"detail but pending", reply(8, 22), nil, "unconfirmed"},
		{"detail but bought", reply(8, 1), nil, "unconfirmed"},
		{"detail but timed out", reply(14, 16), nil, "unconfirmed"},
		{"undecodable body", []byte{0xff, 0xff}, nil, "unconfirmed"},
		{"failed header, no reason", nil, failed(2, nil), "unconfirmed"},
		{"failed header, pending receipt", nil, failed(2, reply(0, 22)), "unconfirmed"},
		{"timeout header, refusal", nil, failed(16, reply(14, 2)), "unconfirmed"},
		{"login header, pending receipt", nil, failed(27, reply(0, 22)), "unconfirmed"},
		{"rate limit header, bought receipt", nil, failed(84, reply(0, 1)), "unconfirmed"},
		{"rate limit header", nil, failed(84, nil), "refused"},
		{"failed header, refusal", nil, failed(2, reply(15, 2)), "refused"},
	}
	for _, c := range cases {
		res, err := redeemVerdict(c.body, c.err)
		if err != nil || res["outcome"] != c.want {
			t.Errorf("%s: %v, %v; want %s", c.name, res, err, c.want)
		}
	}
}
