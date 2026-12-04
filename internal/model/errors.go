package model

import (
	"errors"
	"fmt"
	"strings"
)

const (
	ExitSuccess      = 0
	ExitError        = 1
	ExitConflict     = 2
	ExitVerifyFailed = 3
)

// Machine-readable error codes emitted in `--json` error envelopes.
const (
	ErrCodeValidation   = "validation_error"
	ErrCodeNotFound     = "not_found"
	ErrCodeConflict     = "conflict"
	ErrCodeVerifyFailed = "verify_failed"
	ErrCodeInternal     = "internal_error"
)

// CLIError represents a structured error with an associated process exit code and machine-readable code.
type CLIError struct {
	Code    int
	ErrCode string
	Message string
}

// JSONErrorEnvelope is the frozen `--json` error object emitted on non-zero exits.
type JSONErrorEnvelope struct {
	Error string `json:"error"`
	Code  string `json:"code"`
}

func (e *CLIError) Error() string {
	return e.Message
}

// ExitCode extracts the CLI exit code from err, defaulting to ExitError for non-nil errors.
func ExitCode(err error) int {
	if err == nil {
		return ExitSuccess
	}
	var cliErr *CLIError
	if errors.As(err, &cliErr) {
		return cliErr.Code
	}
	return ExitError
}

// ErrorCode extracts the machine-readable error code string from err.
func ErrorCode(err error) string {
	if err == nil {
		return ""
	}
	var cliErr *CLIError
	if errors.As(err, &cliErr) && cliErr.ErrCode != "" {
		return cliErr.ErrCode
	}
	return ErrCodeInternal
}

// IsNotFound reports whether err represents a not-found condition.
func IsNotFound(err error) bool {
	return ErrorCode(err) == ErrCodeNotFound
}

func ErrValidation(format string, args ...any) error {
	return &CLIError{Code: ExitError, ErrCode: ErrCodeValidation, Message: fmt.Sprintf(format, args...)}
}

func ErrNotFound(format string, args ...any) error {
	return &CLIError{Code: ExitError, ErrCode: ErrCodeNotFound, Message: fmt.Sprintf(format, args...)}
}

func ErrConflict(format string, args ...any) error {
	return &CLIError{Code: ExitConflict, ErrCode: ErrCodeConflict, Message: fmt.Sprintf(format, args...)}
}

func ErrVerify(format string, args ...any) error {
	return &CLIError{Code: ExitVerifyFailed, ErrCode: ErrCodeVerifyFailed, Message: fmt.Sprintf(format, args...)}
}

// Levenshtein computes the edit distance between two strings (case-insensitive).
func Levenshtein(a, b string) int {
	ra := []rune(strings.ToLower(a))
	rb := []rune(strings.ToLower(b))
	la, lb := len(ra), len(rb)
	if la == 0 {
		return lb
	}
	if lb == 0 {
		return la
	}

	prev := make([]int, lb+1)
	curr := make([]int, lb+1)
	for j := 0; j <= lb; j++ {
		prev[j] = j
	}
	for i := 1; i <= la; i++ {
		curr[0] = i
		for j := 1; j <= lb; j++ {
			cost := 1
			if ra[i-1] == rb[j-1] {
				cost = 0
			}
			del := prev[j] + 1
			ins := curr[j-1] + 1
			sub := prev[j-1] + cost
			m := del
			if ins < m {
				m = ins
			}
			if sub < m {
				m = sub
			}
			curr[j] = m
		}
		prev, curr = curr, prev
	}
	return prev[lb]
}

// ClosestMatch finds the closest candidate within maxDist edit distance.
func ClosestMatch(target string, candidates []string, maxDist int) string {
	best := ""
	bestDist := maxDist + 1
	for _, c := range candidates {
		d := Levenshtein(target, c)
		if d < bestDist || (d == bestDist && c < best) {
			bestDist = d
			best = c
		}
	}
	if bestDist <= maxDist {
		return best
	}
	return ""
}
