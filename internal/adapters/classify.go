package adapters

import (
	"strings"

	"github.com/kshitijskumar/dom/internal/errs"
	"github.com/kshitijskumar/dom/internal/provider"
)

var (
	authPatterns = []string{
		"not logged in",
		"not signed in",
		"unauthenticated",
		"401 unauthorized",
		"missing bearer",
		"invalid api key",
		"authentication failed",
		"please run /login",
		"claude auth login",
		"agy login",
		"codex login",
	}
	rateLimitPatterns = []string{
		"rate limit",
		"rate_limit",
		"http 429",
		"status 429",
		"status code 429",
		"error 429",
		"429 too many",
		"too many requests",
		"quota exceeded",
		"resource_exhausted",
		"usage limit",
		"hit your limit",
		"you've hit your",
		"credit balance is too low",
		"credits balance is too low",
	}
)

func matchesAny(text string, patterns []string) bool {
	for _, pat := range patterns {
		if strings.Contains(text, pat) {
			return true
		}
	}
	return false
}

func classifyCommon(combinedLower string) errs.FailureReason {
	if matchesAny(combinedLower, authPatterns) {
		return errs.ReasonAuthFailed
	}
	if matchesAny(combinedLower, rateLimitPatterns) {
		return errs.ReasonRateLimited
	}
	return errs.ReasonCLIError
}

func combineFailureText(stderrTail []byte, r provider.Result) string {
	return strings.ToLower(string(stderrTail) + "\n" + r.ErrorDetail)
}

func classifyWithResumePatterns(stderrTail []byte, r provider.Result, resumePatterns ...string) errs.FailureReason {
	combined := combineFailureText(stderrTail, r)
	if matchesAny(combined, resumePatterns) {
		return errs.ReasonResumeBroken
	}
	return classifyCommon(combined)
}
