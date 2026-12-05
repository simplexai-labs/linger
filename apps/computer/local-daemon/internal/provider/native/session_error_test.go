package native

import (
	"encoding/json"
	"errors"
	"testing"
)

func TestACPSessionNotFoundRequiresSessionSpecificEvidence(t *testing.T) {
	for _, testCase := range []struct {
		name string
		err  error
		want bool
	}{
		{name: "not resumable", err: &acpError{Code: -32602, Message: "session is not resumable"}, want: true},
		{name: "structured reason", err: &acpError{Code: -32602, Data: json.RawMessage(`{"reasonCode":"session_not_found"}`)}, want: true},
		{name: "unrelated invalid params", err: &acpError{Code: -32602, Message: "invalid params"}},
		{name: "authentication", err: &acpError{Code: -32000, Message: "authentication required"}},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			if got := acpSessionNotFound(testCase.err); got != testCase.want {
				t.Fatalf("acpSessionNotFound(%v) = %v, want %v", testCase.err, got, testCase.want)
			}
		})
	}
}

func TestStepcodeSessionNotFoundRequiresStructuredCode(t *testing.T) {
	if !stepcodeSessionNotFound(&stepcodeError{Code: "SESSION_NOT_FOUND"}) {
		t.Fatal("SESSION_NOT_FOUND was not classified")
	}
	for _, err := range []error{
		&stepcodeError{Code: "AUTHENTICATION_REQUIRED"},
		&stepcodeError{Code: "PROTOCOL_VIOLATION", Message: "session not found"},
		errors.New("session not found"),
	} {
		if stepcodeSessionNotFound(err) {
			t.Fatalf("unexpected session_not_found classification: %v", err)
		}
	}
}

func TestZCodeSessionAndAuthenticationErrorsDoNotShareNumericCode(t *testing.T) {
	sessionRPC := &zcodeRPCError{Code: -32001, Data: json.RawMessage(`{"reasonCode":"session_not_found"}`)}
	authRPC := &zcodeRPCError{Code: -32001, Data: json.RawMessage(`{"reasonCode":"authentication_required"}`)}
	ambiguousRPC := &zcodeRPCError{Code: -32001, Message: "request failed"}
	if !zcodeSessionNotFound(sessionRPC) || zcodeAuthenticationError(sessionRPC) {
		t.Fatal("structured session error was misclassified")
	}
	if !zcodeAuthenticationError(authRPC) || zcodeSessionNotFound(authRPC) {
		t.Fatal("structured authentication error was misclassified")
	}
	if zcodeSessionNotFound(ambiguousRPC) || zcodeAuthenticationError(ambiguousRPC) {
		t.Fatal("ambiguous numeric RPC code was treated as a specific failure")
	}
}

func TestZCodeRuntimeFreshAuthenticationFailureIsStructured(t *testing.T) {
	inv, _ := zcodeFixtureInvocation(t, "auth-required")
	_, err := newZCodeRuntime(Profile{Program: inv.Program, Env: zcodeInvocationEnvironment(inv)}).Start(t.Context(), "hello", RunSpec{Dir: t.TempDir(), RuntimeHome: t.TempDir()})
	var startErr *zcodeStartError
	if !errors.As(err, &startErr) || startErr.Code != "authentication_required" {
		t.Fatalf("start error = %v, want authentication_required", err)
	}
}
