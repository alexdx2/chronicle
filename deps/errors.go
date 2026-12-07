package deps

import "fmt"

// Error codes of the workspace pass. They end up in Report.Warnings as
// "<file>: [CODE] message", so a skipped workspace is never silent.
const (
	// CodeWorkspaceParse: a workspace file (go.work, settings.gradle, a
	// solution, a pnpm-workspace.yaml, a members list) could not be read.
	CodeWorkspaceParse = "DEPS_WORKSPACE_PARSE"
	// CodeWorkspaceMember: a member entry names a directory that holds no
	// manifest of the ecosystem.
	CodeWorkspaceMember = "DEPS_WORKSPACE_MEMBER"
)

// Error is a deps-pass failure with a stable code.
type Error struct {
	Code string
	File string
	Err  error
}

func (e *Error) Error() string {
	if e.Err == nil {
		return fmt.Sprintf("%s: [%s]", e.File, e.Code)
	}
	return fmt.Sprintf("%s: [%s] %v", e.File, e.Code, e.Err)
}

func (e *Error) Unwrap() error { return e.Err }

func newError(code, file string, err error) *Error { return &Error{Code: code, File: file, Err: err} }
