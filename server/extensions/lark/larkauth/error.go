package larkauth

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// The host can persist diagnostics. Never quote a response body or arbitrary
// description, which can echo a credential submitted with the request.
func oauthDiagnostic(code string) string {
	switch code {
	case "invalid_grant", "invalid_scope", "invalid_client", "invalid_request",
		"unsupported_grant_type", "unauthorized_client", "access_denied", "expired_token":
		return code
	}
	return ""
}

// oauthDiagnosticWithCode combines an allowlisted OAuth error slug with the platform's
// numeric error code (when non-zero) without quoting any free-form provider text.
func oauthDiagnosticWithCode(oauthErr string, platformCode int) string {
	msg := oauthDiagnostic(oauthErr)
	if msg == "" {
		return ""
	}
	if platformCode != 0 {
		return fmt.Sprintf("%s (code %d)", msg, platformCode)
	}
	return msg
}

// FormatErrorDetail formats a redacted sync error detail string while preserving any
// non-zero platform error code for troubleshooting without duplicating it.
func FormatErrorDetail(kind string, code int, msg string) string {
	msg = strings.TrimSpace(msg)
	if code != 0 {
		tag := "code " + strconv.Itoa(code)
		if !strings.Contains(msg, tag) {
			if msg == "" {
				msg = tag
			} else {
				msg += " (" + tag + ")"
			}
		}
	}
	return strings.TrimSpace(kind + ": " + msg)
}

// PreserveReauthError keeps a previously recorded re-authorization diagnostic when a
// subsequent run ends with context cancellation rather than a fresh authentication error.
func PreserveReauthError(prevErr, nextErr string, runErr error) string {
	if prevErr != "" && (errors.Is(runErr, context.Canceled) || errors.Is(runErr, context.DeadlineExceeded)) {
		return prevErr
	}
	return nextErr
}

// PermanentTenantTokenCode reports whether code is a permanent tenant-token credential or
// app-status error (10003, 10014, 20001, 99991660, 99991665) that must fail fast without
// retrying. Refreshable token codes (99991661, 99991663, 99991664) are intentionally excluded.
// Apply only in the tenant-token fetch path so non-token API codes such as VC 20001 stay isolated.
func PermanentTenantTokenCode(code int) bool {
	switch code {
	case 10003, 10014, 20001, 99991660, 99991665:
		return true
	}
	return false
}

// RetryableTenantTokenFailure reports whether a tenant-token fetch failure with the given HTTP status
// and platform business code is transient and safe to retry. Permanent credential/app-status codes
// and monthly quota exhaustion (99991403) always fail fast, even when wrapped in HTTP 429/5xx.
// When hasAPI is true, code is the structured Feishu business code (0 means no code / empty token);
// when hasAPI is false, transport failures (httpStatus == 0) and HTTP 429/5xx non-JSON responses
// remain retryable while non-429 4xx non-JSON responses fail fast.
func RetryableTenantTokenFailure(httpStatus, code int, hasAPI bool) bool {
	if hasAPI {
		if PermanentTenantTokenCode(code) || code == codeMonthlyQuotaExceeded {
			return false
		}
		if code == 0 || code == codeRateLimited || code == codeOpRateLimited || code == codePlatformInternalError ||
			code == 429 || (code >= 500 && code < 600) {
			return true
		}
		return httpStatus == 429 || httpStatus >= 500
	}
	if httpStatus > 0 {
		return httpStatus == 429 || httpStatus >= 500
	}
	return true
}
