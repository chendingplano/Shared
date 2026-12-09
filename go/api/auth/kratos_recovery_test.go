package auth

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/labstack/echo/v4"
	ory "github.com/ory/client-go"
)

// fakeRecoveryKratos stands in for Kratos' public and admin APIs. It serves
// one recovery flow ("flow-1") and two identities, and records every write.
type fakeRecoveryKratos struct {
	mu          sync.Mutex
	flowState   string
	flowEmail   string // the address the recovery code was sent to; "" = no email node
	passwordPUT map[string]string
	sessionsDEL []string
}

const (
	attackerEmail = "attacker@example.com"
	attackerID    = "id-attacker"
	victimEmail   = "victim@example.com"
	victimID      = "id-victim"
	goodPassword  = "Sturdy-Horse-42-Battery"
)

func (f *fakeRecoveryKratos) handler(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	ids := map[string]string{attackerEmail: attackerID, victimEmail: victimID}
	identity := func(id string) string {
		return fmt.Sprintf(`{"id":%q,"schema_id":"default","state":"active","traits":{"email":"x@example.com"}}`, id)
	}
	switch {
	case r.URL.Path == "/self-service/recovery/flows":
		nodes := `[]`
		if f.flowEmail != "" {
			nodes = fmt.Sprintf(`[{"attributes":{"name":"method","value":"code"}},{"attributes":{"name":"email","value":%q}}]`, f.flowEmail)
		}
		fmt.Fprintf(w, `{"id":"flow-1","state":%q,"ui":{"nodes":%s}}`, f.flowState, nodes)
	case r.URL.Path == "/admin/identities":
		if id, ok := ids[r.URL.Query().Get("credentials_identifier")]; ok {
			fmt.Fprintf(w, `[%s]`, identity(id))
			return
		}
		fmt.Fprint(w, `[]`)
	case strings.HasSuffix(r.URL.Path, "/sessions") && r.Method == http.MethodDelete:
		f.sessionsDEL = append(f.sessionsDEL, strings.Split(r.URL.Path, "/")[3])
		w.WriteHeader(http.StatusNoContent)
	case strings.HasPrefix(r.URL.Path, "/admin/identities/"):
		id := strings.TrimPrefix(r.URL.Path, "/admin/identities/")
		if r.Method == http.MethodPut {
			var body struct {
				Credentials struct {
					Password struct {
						Config struct {
							Password string `json:"password"`
						} `json:"config"`
					} `json:"password"`
				} `json:"credentials"`
			}
			raw, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(raw, &body)
			f.passwordPUT[id] = body.Credentials.Password.Config.Password
		}
		fmt.Fprint(w, identity(id))
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func newFakeRecoveryKratos(t *testing.T) *fakeRecoveryKratos {
	t.Helper()
	f := &fakeRecoveryKratos{flowState: "passed_challenge", flowEmail: attackerEmail, passwordPUT: map[string]string{}}
	server := httptest.NewServer(http.HandlerFunc(f.handler))
	t.Cleanup(server.Close)
	original := kratosClient
	t.Cleanup(func() { kratosClient = original })
	t.Setenv("KRATOS_PUBLIC_URL", server.URL)
	t.Setenv("KRATOS_ADMIN_URL", server.URL)
	t.Setenv("APP_BASE_URL", "")
	t.Setenv("ENV", "")
	InitKratosClient()
	return f
}

// submitNewPassword calls the set-password handler the way the browser does.
// emailCookie is what an attacker controls: the old code trusted it.
func submitNewPassword(t *testing.T, emailCookie, password string) *httptest.ResponseRecorder {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"password": password})
	req := httptest.NewRequest(http.MethodPost, "/auth/settings", strings.NewReader(string(body)))
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(&http.Cookie{Name: "recovery_flow", Value: "flow-1"})
	if emailCookie != "" {
		req.AddCookie(&http.Cookie{Name: "recovery_email", Value: emailCookie})
	}
	resp := httptest.NewRecorder()
	if err := HandleSettingsSubmitKratos(echo.New().NewContext(req, resp)); err != nil {
		t.Fatal(err)
	}
	return resp
}

// The reset hole: an attacker proves their own address, then names the
// victim's address in the browser-held cookie. The password that changes must
// be the one behind the address Kratos mailed the code to, never the cookie's.
func TestSettingsSubmitIgnoresEmailCookie(t *testing.T) {
	f := newFakeRecoveryKratos(t)

	resp := submitNewPassword(t, victimEmail, goodPassword)

	if _, changed := f.passwordPUT[victimID]; changed {
		t.Fatal("the victim's password was changed by a flow that proved the attacker's address")
	}
	if resp.Code != http.StatusOK || f.passwordPUT[attackerID] != goodPassword {
		t.Fatalf("status %d, writes %v: want the flow's own account updated", resp.Code, f.passwordPUT)
	}
}

func TestSettingsSubmitWorksWithoutEmailCookie(t *testing.T) {
	f := newFakeRecoveryKratos(t)
	if resp := submitNewPassword(t, "", goodPassword); resp.Code != http.StatusOK || f.passwordPUT[attackerID] != goodPassword {
		t.Fatalf("status %d, writes %v", resp.Code, f.passwordPUT)
	}
}

func TestSettingsSubmitRefusals(t *testing.T) {
	cases := []struct {
		name      string
		state     string
		flowEmail string
		password  string
		want      int
	}{
		{"flow not passed", "sent_email", attackerEmail, goodPassword, http.StatusUnauthorized},
		{"flow has no address", "passed_challenge", "", goodPassword, http.StatusUnauthorized},
		{"address has no account", "passed_challenge", "nobody@example.com", goodPassword, http.StatusUnauthorized},
		{"short password", "passed_challenge", attackerEmail, "Short1", http.StatusBadRequest},
		{"no digit or capital", "passed_challenge", attackerEmail, "alllowercaseletters", http.StatusBadRequest},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeRecoveryKratos(t)
			f.flowState, f.flowEmail = tc.state, tc.flowEmail
			resp := submitNewPassword(t, victimEmail, tc.password)
			if resp.Code != tc.want {
				t.Fatalf("status = %d, want %d (%s)", resp.Code, tc.want, resp.Body.String())
			}
			if len(f.passwordPUT) != 0 {
				t.Fatalf("a refused reset still wrote a password: %v", f.passwordPUT)
			}
		})
	}
}

// After a reset, whoever was signed in as that account (possibly the reason
// for the reset) is signed out, including lookups still held in the cache.
func TestSettingsSubmitEndsExistingSessions(t *testing.T) {
	f := newFakeRecoveryKratos(t)
	key := sessionCacheKey("old-cookie", "")
	otherKey := sessionCacheKey("someone-else", "")
	putCachedSession(key, &ory.Session{Identity: &ory.Identity{Id: attackerID}})
	putCachedSession(otherKey, &ory.Session{Identity: &ory.Identity{Id: victimID}})
	t.Cleanup(func() { evictCachedSession(key); evictCachedSession(otherKey) })

	if resp := submitNewPassword(t, "", goodPassword); resp.Code != http.StatusOK {
		t.Fatalf("status = %d", resp.Code)
	}
	if len(f.sessionsDEL) != 1 || f.sessionsDEL[0] != attackerID {
		t.Fatalf("sessions ended for %v, want [%s]", f.sessionsDEL, attackerID)
	}
	if getCachedSession(key) != nil {
		t.Fatal("the account's cached session outlived the reset")
	}
	if getCachedSession(otherKey) == nil {
		t.Fatal("another account's cached session was dropped")
	}

	putCachedSession(key, &ory.Session{Id: "session-9"})
	EvictCachedSessionByID("session-9")
	if getCachedSession(key) != nil || getCachedSession(otherKey) == nil {
		t.Fatal("evicting one session by id dropped the wrong entries")
	}
}

// The set-password page's load check must not depend on the email cookie either.
func TestSettingsFlowNeedsOnlyThePassedFlow(t *testing.T) {
	f := newFakeRecoveryKratos(t)
	call := func() int {
		req := httptest.NewRequest(http.MethodGet, "/auth/settings", nil)
		req.AddCookie(&http.Cookie{Name: "recovery_flow", Value: "flow-1"})
		resp := httptest.NewRecorder()
		if err := HandleSettingsFlowKratos(echo.New().NewContext(req, resp)); err != nil {
			t.Fatal(err)
		}
		return resp.Code
	}
	if got := call(); got != http.StatusOK {
		t.Fatalf("passed flow: status = %d, want 200", got)
	}
	f.flowState = "sent_email"
	if got := call(); got != http.StatusUnauthorized {
		t.Fatalf("unpassed flow: status = %d, want 401", got)
	}
}

// One address can be sent only a few recovery emails per window, and the
// refusal reads the same for an address with no account.
func TestRecoveryEmailStepIsRateLimitedPerAddress(t *testing.T) {
	newFakeRecoveryKratos(t) // unknown paths answer 404, which the handler reports as an upstream error
	ask := func(email string) int {
		body, _ := json.Marshal(map[string]string{"email": email})
		req := httptest.NewRequest(http.MethodPost, "/auth/recovery", strings.NewReader(string(body)))
		req.Header.Set("Content-Type", "application/json")
		resp := httptest.NewRecorder()
		if err := HandleRecoverySubmitKratos(echo.New().NewContext(req, resp)); err != nil {
			t.Fatal(err)
		}
		return resp.Code
	}
	limit := StrictRateLimitConfig().MaxAttempts
	for i := 0; i < limit; i++ {
		if got := ask(" Flooded@Example.com"); got == http.StatusTooManyRequests {
			t.Fatalf("request %d of %d was refused", i+1, limit)
		}
	}
	if got := ask("flooded@example.com"); got != http.StatusTooManyRequests {
		t.Fatalf("request past the limit: status = %d, want 429", got)
	}
	if got := ask("someone-else@example.com"); got == http.StatusTooManyRequests {
		t.Fatal("another address was refused too")
	}
}

func TestRateLimitMiddlewareRefusesPastTheLimit(t *testing.T) {
	limiter := NewRateLimiter(RateLimitConfig{MaxAttempts: 12, WindowDuration: time.Minute, BlockDuration: time.Minute, KeyFunc: defaultKeyFunc})
	handler := RateLimitMiddleware(limiter)(func(c echo.Context) error { return c.NoContent(http.StatusOK) })
	call := func() *httptest.ResponseRecorder {
		resp := httptest.NewRecorder()
		if err := handler(echo.New().NewContext(httptest.NewRequest(http.MethodPost, "/", nil), resp)); err != nil {
			t.Fatal(err)
		}
		return resp
	}
	if got := call().Header().Get("X-RateLimit-Remaining"); got != "11" {
		t.Fatalf("remaining header = %q, want 11", got)
	}
	for i := 0; i < 11; i++ {
		call()
	}
	if got := call().Code; got != http.StatusTooManyRequests {
		t.Fatalf("call past the limit: status = %d, want 429", got)
	}
}

// A right password on an unverified account must not leave a usable session:
// no cookie goes out, and the session Kratos made is ended.
func TestLoginUnverifiedGetsNoSession(t *testing.T) {
	var loggedOut string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/self-service/login/api":
			fmt.Fprint(w, `{"id":"flow","state":"choose_method","type":"api","request_url":"http://kratos.test/x","issued_at":"2026-11-20T00:00:00Z","expires_at":"2099-11-20T00:00:00Z","ui":{"action":"http://kratos.test/x","method":"POST","nodes":[]}}`)
		case r.URL.Path == "/self-service/login":
			fmt.Fprint(w, `{"session_token":"fresh-token","session":{"id":"s1","active":true,"authenticator_assurance_level":"aal1","identity":{"id":"u1","schema_id":"default","schema_url":"http://kratos.test/s","traits":{"email":"new@example.com"},"verifiable_addresses":[{"id":"a1","value":"new@example.com","verified":false,"via":"email","status":"sent"}]}}}`)
		case r.URL.Path == "/self-service/logout/api" && r.Method == http.MethodDelete:
			var body ory.PerformNativeLogoutBody
			_ = json.NewDecoder(r.Body).Decode(&body)
			loggedOut = body.SessionToken
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{}`)
		}
	}))
	defer server.Close()
	original := kratosClient
	t.Cleanup(func() { kratosClient = original })
	t.Setenv("KRATOS_PUBLIC_URL", server.URL)
	t.Setenv("KRATOS_ADMIN_URL", server.URL)
	InitKratosClient()

	req := httptest.NewRequest(http.MethodPost, "/auth/email/login", strings.NewReader(`{"email":"new@example.com","password":"`+goodPassword+`"}`))
	req.Header.Set("Content-Type", "application/json")
	resp := httptest.NewRecorder()
	if err := HandleEmailLoginKratos(echo.New().NewContext(req, resp)); err != nil {
		t.Fatal(err)
	}
	if resp.Code != http.StatusForbidden || !strings.Contains(resp.Body.String(), "EMAIL_NOT_VERIFIED") {
		t.Fatalf("status %d body %s", resp.Code, resp.Body.String())
	}
	for _, cookie := range resp.Result().Cookies() {
		if cookie.Name == "session_token" && cookie.Value != "" {
			t.Fatal("an unverified login was handed a session cookie")
		}
	}
	if loggedOut != "fresh-token" {
		t.Fatalf("session ended for token %q, want the one just issued", loggedOut)
	}
}

// A lookup already on its way to Kratos when the session is ended must not
// put the ended session back in the cache.
func TestEvictedSessionIsNotCachedAgain(t *testing.T) {
	identity := &ory.Identity{Id: "id-evicted"}
	byIdentity := &ory.Session{Id: "session-a", Identity: identity}
	EvictCachedSessionsForIdentity("id-evicted")
	putCachedSession("key-a", byIdentity)
	if getCachedSession("key-a") != nil {
		t.Fatal("a session of an identity just signed out was cached again")
	}
	EvictCachedSessionByID("session-b")
	putCachedSession("key-b", &ory.Session{Id: "session-b", Identity: &ory.Identity{Id: "id-other"}})
	if getCachedSession("key-b") != nil {
		t.Fatal("a session just ended by id was cached again")
	}
	putCachedSession("key-c", &ory.Session{Id: "session-c", Identity: &ory.Identity{Id: "id-other"}})
	if getCachedSession("key-c") == nil {
		t.Fatal("an unrelated session was not cached")
	}
	evictCachedSession("key-c")
}
