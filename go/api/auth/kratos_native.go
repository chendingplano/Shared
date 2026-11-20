package auth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	ory "github.com/ory/client-go"
)

// ErrNativeSession is returned for invalid credentials, an inactive account, or
// a session that no longer grants access.
var ErrNativeSession = errors.New("Kratos native authentication rejected")

func (k *KratosClient) submitNativePassword(ctx context.Context, flow, identifier, password string) (*ory.SuccessfulNativeLogin, *http.Response, error) {
	return k.client.FrontendAPI.UpdateLoginFlow(ctx).Flow(flow).
		UpdateLoginFlowBody(ory.UpdateLoginFlowWithPasswordMethodAsUpdateLoginFlowBody(&ory.UpdateLoginFlowWithPasswordMethod{
			Method: "password", Identifier: identifier, Password: password,
		})).Execute()
}

// LoginNativePassword authenticates an identifier from a non-browser client.
func (k *KratosClient) LoginNativePassword(ctx context.Context, identifier, password string) (string, error) {
	if k == nil {
		return "", errors.New("Kratos is not configured")
	}
	if identifier == "" || password == "" {
		return "", ErrNativeSession
	}
	flow, resp, err := k.client.FrontendAPI.CreateNativeLoginFlow(ctx).Execute()
	if err != nil {
		return "", nativeRequestError("create native login", resp)
	}
	login, resp, err := k.submitNativePassword(ctx, flow.Id, identifier, password)
	if err != nil {
		if resp != nil && resp.StatusCode == http.StatusBadRequest {
			return "", ErrNativeSession
		}
		return "", nativeRequestError("submit native login", resp)
	}
	if login.GetSessionToken() == "" {
		return "", ErrNativeSession
	}
	return login.GetSessionToken(), nil
}

// ValidateNativeSession checks a token directly with Kratos and requires an
// active identity. It bypasses the browser session cache for immediate revocation.
func (k *KratosClient) ValidateNativeSession(ctx context.Context, token string) (string, error) {
	if k == nil {
		return "", errors.New("Kratos is not configured")
	}
	if token == "" {
		return "", ErrNativeSession
	}
	session, resp, err := k.client.FrontendAPI.ToSession(ctx).XSessionToken(token).Execute()
	if err != nil {
		return "", nativeRequestError("validate native session", resp)
	}
	if session == nil || !session.GetActive() || session.Identity == nil || session.Identity.Id == "" ||
		session.Identity.GetState() != "active" || !session.GetExpiresAt().After(time.Now()) {
		return "", ErrNativeSession
	}
	return session.Identity.Id, nil
}

// LogoutNativeSession revokes the token for a non-browser client.
func (k *KratosClient) LogoutNativeSession(ctx context.Context, token string) error {
	if k == nil {
		return errors.New("Kratos is not configured")
	}
	if token == "" {
		return ErrNativeSession
	}
	resp, err := k.client.FrontendAPI.PerformNativeLogout(ctx).
		PerformNativeLogoutBody(ory.PerformNativeLogoutBody{SessionToken: token}).Execute()
	if err != nil {
		return nativeRequestError("logout native session", resp)
	}
	return nil
}

func nativeRequestError(action string, resp *http.Response) error {
	// SDK errors can include response bodies. Keep those out of logs.
	if resp == nil {
		return fmt.Errorf("Kratos %s request failed", action)
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return ErrNativeSession
	}
	return fmt.Errorf("Kratos %s request returned HTTP %d", action, resp.StatusCode)
}
