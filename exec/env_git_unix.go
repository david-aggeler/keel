//go:build unix

package exec

// gitPipeSupported: SetGitCredential passes its pipes as extra descriptors,
// which os/exec supports on unix only.
const gitPipeSupported = true
