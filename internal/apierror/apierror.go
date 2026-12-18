// Package apierror writes the one error envelope the HTTP API uses for every
// error response.
package apierror

import (
	"encoding/json"
	"net/http"
)

const (
	CodeUnauthenticated     = "unauthenticated"
	CodeForbidden           = "forbidden"
	CodeNotFound            = "not_found"
	CodeInvalidBody         = "invalid_body"
	CodeInvalidSpec         = "invalid_spec"
	CodeInvalidThreatModel  = "invalid_threat_model"
	CodeInvalidDesignRecord = "invalid_design_record"
	CodeNameMismatch        = "name_mismatch"
	CodeInvalidSupersedes   = "invalid_supersedes"
	CodeConflict            = "conflict"
	CodeInvalidTransition   = "invalid_transition"
	CodeVersionRetired      = "version_retired"
	CodeInvalidBinding      = "invalid_binding"
	CodeVersionNotRunnable  = "version_not_runnable"
	CodeUnsupportedShape    = "unsupported_shape"
	CodeRunNotStarted       = "run_not_started"
	CodeInternal            = "internal"
)

type envelope struct {
	Error body `json:"error"`
}

// The error is an object rather than a string so that fields can be added
// later without changing the shape clients already parse.
type body struct {
	Code    string  `json:"code"`
	Message string  `json:"message"`
	Faults  []Fault `json:"faults,omitempty"`
}

// Fault is one place in a document the request carried that was refused.
// Path is an RFC 6901 JSON Pointer into that document.
type Fault struct {
	Path    string `json:"path"`
	Message string `json:"message"`
}

// Write sends status with the envelope. code is a stable identifier clients
// can branch on; message is for people and may change.
func Write(w http.ResponseWriter, status int, code, message string) {
	WriteFaults(w, status, code, message, nil)
}

// WriteFaults is Write with the faults of a refused document.
func WriteFaults(w http.ResponseWriter, status int, code, message string, faults []Fault) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(envelope{Error: body{Code: code, Message: message, Faults: faults}})
}
