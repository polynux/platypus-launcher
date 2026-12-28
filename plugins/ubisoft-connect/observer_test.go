package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// The observer passes the fields the driver reads and nothing else: every
// payload here also carries secrets, at each depth. It runs in node, with the
// few browser globals it touches.
func TestObserverPassesOnlyWhatTheDriverReads(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node isn't installed")
	}
	const secret = `"myTicket":"SECRET","myProfileId":"SECRET","myEmail":"SECRET"`
	download := `{"myId":"111","myGameId":111,"myType":"T","myState":2,"myIsActive":true,` + secret + `}`
	passed := `{"myId":"111","myGameId":111,"myState":2,"myIsActive":true}`
	for _, tc := range [][3]string{ // message, payload, what passes
		{"QueryResultGetConnectGameStateInfo", `{"myGamesMap":{"111":{"myName":"PoP","myState":3,"myHasPendingPatch":true,"myIsDownloadNeeded":false,"myIsAutoPatchEnabled":true,"mySpaceId":"SECRET",` + secret + `}},` + secret + `}`,
			`{"myGamesMap":{"111":{"myName":"PoP","myState":3,"myHasPendingPatch":true,"myIsDownloadNeeded":false,"myIsAutoPatchEnabled":true}}}`},
		{"MessageGameDownloadAdded", `{"myDownload":` + download + `,` + secret + `}`, `{"myDownload":` + passed + `}`},
		{"QueryResultGetDownloadQueue", `{"myIsPaused":true,"myDownloads":[` + download + `],` + secret + `}`, `{"myIsPaused":true,"myDownloads":[` + passed + `]}`},
		{"MessageDownloadQueueUpdated", `{"myUpdateType":0,"myDownloads":[` + download + `],` + secret + `}`, `{"myUpdateType":0,"myDownloads":[` + passed + `]}`},
		{"MessageGameDownloadActiveChanged", `{"myId":"111",` + secret + `}`, `{"myId":"111"}`},
		{"MessageDownloadStateUpdated", `{"myId":"111","myState":2,` + secret + `}`, `{"myId":"111","myState":2}`},
		{"MessageDownloadFailed", `{"myId":"111","myError":2,` + secret + `}`, `{"myId":"111","myError":2}`},
		{"MessageDownloadSetupFailed", `{"myGameId":111,"myError":3,"myPrivateError":"SECRET",` + secret + `}`, `{"myGameId":111,"myError":3}`},
		{"MessageGameStateUpdated", `{"myGameId":111,"myState":1,"myIsDownloadNeeded":true,` + secret + `}`, `{"myGameId":111,"myState":1,"myIsDownloadNeeded":true}`},
		{"QueryResultGetGameAutoPatchSettings", `{"myProductId":111,"myEnabled":false,` + secret + `}`, `{"myProductId":111,"myEnabled":false}`},
		{"MessageVerifyGameProgress", `{"myGameId":111,"myFilename":"SECRET","myTotalProgress":0.5,` + secret + `}`, `{"myGameId":111,"myTotalProgress":0.5}`},
		{"MessageVerifyGameCompleted", `{"myGameId":111,"myCorruptedMandatoryFilesCount":1,"myCorruptedOptionalFilesCount":2,` + secret + `}`, `{"myGameId":111,"myCorruptedMandatoryFilesCount":1,"myCorruptedOptionalFilesCount":2}`},
		{"MessageGamePatchInfo", `{"myIsForced":false,"myIsRequired":true,"myItems":["SECRET"],` + secret + `}`, `{"myIsForced":false,"myIsRequired":true}`},
		{"MessageDownloadSetupActivationRequired", `{"myGameId":111,"myKey":"SECRET"}`, `null`},
		{"QueryResultGetSecureStorageItem", `{"myValue":"SECRET"}`, `null`},
	} {
		t.Run(tc[0], func(t *testing.T) {
			script := `const out = []; global.window = { __platypus: (s) => out.push(s) }; global.document = { querySelectorAll: () => [] };
` + bridgeObserver + `
window.umpMessage = function () {}; window.umpMessage(` + strconvQuote(tc[0]) + `, ` + strconvQuote(tc[1]) + `, 1);
console.log(out.join("\n")); process.exit(0);`
			file := filepath.Join(t.TempDir(), "run.cjs")
			if err := os.WriteFile(file, []byte(script), 0o644); err != nil {
				t.Fatal(err)
			}
			raw, err := exec.Command(node, file).CombinedOutput()
			if err != nil {
				t.Fatalf("%v: %s", err, raw)
			}
			if strings.Contains(string(raw), "SECRET") {
				t.Errorf("a secret left the page: %s", raw)
			}
			var got struct {
				N string `json:"n"`
				P any    `json:"p"`
			}
			var want any
			if json.Unmarshal(raw, &got) != nil || json.Unmarshal([]byte(tc[2]), &want) != nil || got.N != tc[0] || !reflect.DeepEqual(got.P, want) {
				t.Errorf("passed %s, want %s with %s", raw, tc[0], tc[2])
			}
		})
	}
}

func strconvQuote(s string) string {
	q, _ := json.Marshal(s)
	return string(q)
}
