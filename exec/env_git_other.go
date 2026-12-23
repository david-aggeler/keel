//go:build !unix

package exec

// gitPipeSupported: os/exec has no ExtraFiles on this platform, so
// SetGitCredential fails the start (keel/requirement-211).
const gitPipeSupported = false
