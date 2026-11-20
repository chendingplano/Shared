package auth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	ory "github.com/ory/client-go"
)

func TestNativePasswordSessionLifecycle(t *testing.T) {
	var inactive, loggedOut atomic.Bool
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/self-service/login/api":
			_, _ = fmt.Fprint(w, `{"id":"flow","state":"choose_method","type":"api","request_url":"http://kratos.test/self-service/login/api","issued_at":"2026-11-20T00:00:00Z","expires_at":"2099-11-20T00:00:00Z","ui":{"action":"http://kratos.test/self-service/login","method":"POST","nodes":[]}}`)
		case r.Method == http.MethodPost && r.URL.Path == "/self-service/login":
			var body ory.UpdateLoginFlowWithPasswordMethod
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Method != "password" ||
				body.Identifier != "5550100123" || body.Password != "fixture" || r.URL.Query().Get("flow") != "flow" {
				t.Error("native login submitted an invalid request")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			_, _ = fmt.Fprint(w, `{"session_token":"fixture-session","session":{"id":"fixture-id"}}`)
		case r.Method == http.MethodGet && r.URL.Path == "/sessions/whoami":
			if r.Header.Get("X-Session-Token") != "fixture-session" || loggedOut.Load() {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = fmt.Fprint(w, `{"error":{"message":"session required"}}`)
				return
			}
			state := "active"
			if inactive.Load() {
				state = "inactive"
			}
			_, _ = fmt.Fprintf(w, `{"id":"fixture-id","active":true,"expires_at":"2099-11-20T00:00:00Z","identity":{"id":"fixture-account","schema_id":"default","schema_url":"http://kratos.test/schema","state":%q,"traits":{}}}`, state)
		case r.Method == http.MethodDelete && r.URL.Path == "/self-service/logout/api":
			var body ory.PerformNativeLogoutBody
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.SessionToken != "fixture-session" {
				t.Error("native logout submitted an invalid request")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			loggedOut.Store(true)
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer mock.Close()

	cfg := ory.NewConfiguration()
	cfg.Servers = ory.ServerConfigurations{{URL: mock.URL}}
	client := &KratosClient{client: ory.NewAPIClient(cfg)}
	ctx := context.Background()
	token, err := client.LoginNativePassword(ctx, "5550100123", "fixture")
	if err != nil || token != "fixture-session" {
		t.Fatalf("native login did not return fixture session: %v", err)
	}
	if account, err := client.ValidateNativeSession(ctx, token); err != nil || account != "fixture-account" {
		t.Fatalf("native session account = %q, err = %v", account, err)
	}
	inactive.Store(true)
	if _, err := client.ValidateNativeSession(ctx, token); !errors.Is(err, ErrNativeSession) {
		t.Fatalf("inactive account validation error = %v", err)
	}
	inactive.Store(false)
	if err := client.LogoutNativeSession(ctx, token); err != nil {
		t.Fatal(err)
	}
	if _, err := client.ValidateNativeSession(ctx, token); !errors.Is(err, ErrNativeSession) {
		t.Fatalf("revoked session validation error = %v", err)
	}
}
