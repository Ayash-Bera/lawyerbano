package api

import (
	"encoding/json"
	"net/http/httptest"
	"testing"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
)

func TestManagedSecurityCapability(t *testing.T) {
	for _, mode := range []string{"ready", "held", "absent", "unsupported", "nil service", "typed nil service", "nil accounts", "typed nil accounts"} {
		t.Run(mode, func(t *testing.T) {
			o, _, _, _ := securityEntryFixture(t)
			o.SetReady(true)
			switch mode {
			case "held":
				o.SetReady(false)
			case "absent":
				o = nil
			case "unsupported":
				o.Service = &authFixture{}
			case "nil service":
				o.Service = nil
			case "typed nil service":
				o.Service = (*identity.Service)(nil)
			case "nil accounts":
				o.Accounts = nil
			case "typed nil accounts":
				o.Accounts = (*securityEntryAccounts)(nil)
			}
			w := httptest.NewRecorder()
			New(Options{Identity: o}).ServeHTTP(w, httptest.NewRequest("GET", "/v1/capabilities", nil))
			var body struct {
				Data map[string]bool `json:"data"`
			}
			if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &body) != nil {
				t.Fatal("capability response unavailable")
			}
			value, present := body.Data["managed_security"]
			if !present || value != (mode == "ready") {
				t.Fatalf("capability=%v present=%v", value, present)
			}
		})
	}
}
