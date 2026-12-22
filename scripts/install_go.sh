#!/bin/bash
# Install Go to $HOME/go (this host's GOROOT) and let ~/.profile own PATH.
#
# Idempotent: if $HOME/go already matches $GO_VERSION the script exits early.
# If the installed version differs (older or newer), the pinned version replaces
# it — there is only ever one Go per user at $HOME/go.
#
# Staged swap: the archive is extracted into a staging directory under $HOME
# (same filesystem as $HOME/go) and validated (VERSION and `go version` must
# both report go$GO_VERSION; `go version` runs with GOROOT, GOFLAGS and the
# go.env file ignored, so the caller's Go environment cannot fail a valid
# tree). Only then is the prior $HOME/go renamed to a backup and the staged
# tree renamed into place. If the second rename fails, or SIGHUP, SIGINT or
# SIGTERM arrives between the two renames, the EXIT trap renames the backup
# back. A failed extract, validate or swap step exits non-zero, names the
# step, and leaves $HOME/go as it was before the run (or absent, on a first
# install). The staging directory, and the backup on success, are removed on
# every exit path, with one exception: when the backup cannot be renamed back,
# the staging directory is kept and stderr names the backup path. A staging
# directory that is left behind (that case, SIGKILL, power loss, or a failed
# removal) is reported by the next run.
#
# GOROOT is $HOME/go and GOPATH is separate at $HOME/.gopath (per the operator's
# ~/.claude/CLAUDE.md convention), so no sudo is needed: everything written here
# is under the user's own $HOME. PATH already includes $HOME/go/bin via
# ~/.profile; this script does not touch any system-wide profile.
#
# When upgrading, the auto-downloaded toolchains under
# $GOPATH/pkg/mod/golang.org/toolchain@* are also pruned so stale minor
# versions don't accumulate. GOTOOLCHAIN=auto (the Go default) will repopulate
# the cache on demand if a future project pins a newer release than what's
# installed here — bump $GO_VERSION below to absorb such a project rather than
# letting the cache fill up.
#
# Integrity: the downloaded archive is verified against GO_SHA256 before
# $HOME/go is touched. A bump of GO_VERSION (or ARCH) must update GO_SHA256 in
# the same commit, with the digest published at https://go.dev/dl/?mode=json.
# There is no override: a missing, malformed or mismatched digest, or a host
# without sha256sum, refuses the install and leaves $HOME/go unchanged.

set -euo pipefail

# Pinned latest stable. Bump in lockstep with go.mod's `go <version>` line.
# DHF-REQ: keel/requirement-12 (keel/ac-39)
GO_VERSION="1.27.5"
ARCH="amd64"
# SHA-256 of go${GO_VERSION}.linux-${ARCH}.tar.gz as published by go.dev.
# DHF-REQ: keel/requirement-221 (keel/ac-1048)
GO_SHA256="174b28eaedab04ef98bf14ee72d24122d14f66fcde618c76028b61d9f88fff91"
TARBALL="go${GO_VERSION}.linux-${ARCH}.tar.gz"
DOWNLOAD_URL="https://dl.google.com/go/${TARBALL}"
INSTALL_DIR="${HOME}"
GOROOT_DIR="${INSTALL_DIR}/go"
GO_BIN="${GOROOT_DIR}/bin/go"
GO_VERSION_FILE="${GOROOT_DIR}/VERSION"

# Detect the on-disk Go version. $HOME/go/VERSION carries the literal "go1.X.Y"
# string written by the upstream tarball; cheaper and more reliable than parsing
# `go version` (which can be hijacked by GOTOOLCHAIN auto-download into reporting
# a downloaded toolchain).
installed_version() {
	if [[ -r "$GO_VERSION_FILE" ]]; then
		head -n1 "$GO_VERSION_FILE" | sed 's/^go//'
	else
		echo ""
	fi
}

# Report staging directories an earlier run left behind. A go.prior inside one
# is a prior GOROOT that was never restored.
for leftover in "${INSTALL_DIR}"/.go-install.*; do
	[[ -e "${leftover}" || -L "${leftover}" ]] || continue
	if [[ -e "${leftover}/go.prior" || -L "${leftover}/go.prior" ]]; then
		echo "install_go.sh: warning: leftover staging directory ${leftover} holds a prior GOROOT at ${leftover}/go.prior; restore or remove it by hand" >&2
	else
		echo "install_go.sh: warning: leftover staging directory ${leftover}; remove it by hand" >&2
	fi
done

CURRENT="$(installed_version)"
if [[ "$CURRENT" == "$GO_VERSION" ]]; then
	echo "Go ${GO_VERSION} already installed at ${GOROOT_DIR} — nothing to do."
	exit 0
fi

if [[ -n "$CURRENT" ]]; then
	echo "Replacing Go ${CURRENT} → ${GO_VERSION} at ${GOROOT_DIR}..."
else
	echo "Installing Go ${GO_VERSION} to ${GOROOT_DIR}..."
fi

# Fail closed before the download: a missing or malformed digest, or no tool to
# compute one, must never skip verification.
# DHF-REQ: keel/requirement-221 (keel/ac-1048, keel/ac-1050)
if [[ ! "$GO_SHA256" =~ ^[0-9a-f]{64}$ ]]; then
	echo "install_go.sh: expected digest GO_SHA256 is missing or malformed (want 64 lowercase hex characters): \"${GO_SHA256}\"" >&2
	exit 1
fi
if ! command -v sha256sum >/dev/null 2>&1; then
	echo "install_go.sh: required tool sha256sum not found on PATH; refusing to install ${TARBALL} unverified" >&2
	exit 1
fi

# The archive must live outside $HOME/go: the swap below moves that tree away.
# Compare physical paths so a symlinked TMPDIR cannot hide the overlap.
# DHF-REQ: keel/requirement-221 (keel/ac-1046)
# The path check cannot see bind mounts; the fd-based extract below is what
# keeps the verified archive readable. This guard turns the plain overlap into
# a clear refusal.
TMP_BASE="${TMPDIR:-/tmp}"
if ! TMP_REAL="$(CDPATH='' cd -P -- "${TMP_BASE}" 2>/dev/null && pwd -P)"; then
	echo "install_go.sh: TMPDIR \"${TMP_BASE}\" is not an accessible directory; refusing to install" >&2
	exit 1
fi
if [[ -d "${GOROOT_DIR}" ]]; then
	if ! GOROOT_REAL="$(CDPATH='' cd -P -- "${GOROOT_DIR}" 2>/dev/null && pwd -P)"; then
		echo "install_go.sh: ${GOROOT_DIR} exists but is not an accessible directory; refusing to install" >&2
		exit 1
	fi
	if [[ "${TMP_REAL}" == "${GOROOT_REAL}" || "${TMP_REAL}" == "${GOROOT_REAL}/"* ]]; then
		echo "install_go.sh: TMPDIR \"${TMP_BASE}\" resolves inside ${GOROOT_DIR}, which the install replaces; set TMPDIR outside it" >&2
		exit 1
	fi
fi

ARCHIVE=""
STAGE=""
BACKUP_DIR=""
KEEP_STAGE=""
# Set before the prior GOROOT moves to the backup; cleared after the staged
# tree is in place. While set, the EXIT trap restores the backup.
SWAP_PENDING=""

# restore_prior renames the backup back to $HOME/go after an incomplete swap.
# DHF-REQ: keel/requirement-222 (keel/ac-1047, keel/ac-1063)
restore_prior() {
	if [[ ! -e "${BACKUP_DIR}" && ! -L "${BACKUP_DIR}" ]]; then
		return 0
	fi
	if [[ -e "${GOROOT_DIR}" || -L "${GOROOT_DIR}" ]]; then
		# The staged tree landed before the interrupt; the install is complete.
		return 0
	fi
	if mv -T -- "${BACKUP_DIR}" "${GOROOT_DIR}"; then
		echo "install_go.sh: prior GOROOT restored to ${GOROOT_DIR}" >&2
	else
		KEEP_STAGE=1
		echo "install_go.sh: cannot restore the prior GOROOT; it is kept at ${BACKUP_DIR}" >&2
	fi
}

# cleanup never changes the exit status: a completed install whose staging
# directory cannot be removed still exits 0, and stderr names the leftover.
cleanup() {
	[[ -z "${ARCHIVE}" ]] || rm -f -- "${ARCHIVE}" || true
	if [[ -n "${SWAP_PENDING}" ]]; then
		restore_prior
	fi
	if [[ -n "${STAGE}" && -z "${KEEP_STAGE}" ]]; then
		chmod -R u+w "${STAGE}" 2>/dev/null || true
		if ! rm -rf -- "${STAGE}"; then
			echo "install_go.sh: warning: cannot remove staging directory ${STAGE}; remove it by hand" >&2
		fi
	fi
}
trap cleanup EXIT
# Exit through the EXIT trap on a signal, so an interrupted swap is restored.
trap 'echo "install_go.sh: interrupted by SIGHUP" >&2; exit 129' HUP
trap 'echo "install_go.sh: interrupted by SIGINT" >&2; exit 130' INT
trap 'echo "install_go.sh: interrupted by SIGTERM" >&2; exit 143' TERM
ARCHIVE="$(mktemp "${TMP_REAL}/${TARBALL}.XXXXXX")"

echo "Downloading ${TARBALL}..."
curl -fsSL "${DOWNLOAD_URL}" -o "${ARCHIVE}"

# Hash and extract the same inode: fd 3 feeds the digest, fd 4 feeds tar. The
# path is unlinked right after the open, so nothing that later removes or
# replaces a file at that path (rm -rf of $HOME/go through a bind mount, a temp
# cleaner) can change what tar reads.
# DHF-REQ: keel/requirement-221 (keel/ac-1040, keel/ac-1046)
exec 3<"${ARCHIVE}" 4<"${ARCHIVE}"
rm -f -- "${ARCHIVE}"
ARCHIVE=""

# Verify the completed download before $HOME/go or the toolchain cache changes.
# Hash a stream: with a file operand GNU sha256sum escapes a path holding a
# backslash or newline and prefixes the digest with "\".
ACTUAL_SHA256="$(sha256sum <&3)"
exec 3<&-
ACTUAL_SHA256="${ACTUAL_SHA256%% *}"
if [[ "$ACTUAL_SHA256" != "$GO_SHA256" ]]; then
	echo "install_go.sh: SHA-256 mismatch for ${TARBALL}: expected ${GO_SHA256}, actual ${ACTUAL_SHA256}; archive deleted, ${GOROOT_DIR} unchanged" >&2
	exit 1
fi
echo "SHA-256 verified for ${TARBALL}: ${ACTUAL_SHA256}"

# Stage on the same filesystem as $HOME/go so the swap is two renames.
# DHF-REQ: keel/requirement-222
if ! STAGE="$(mktemp -d "${INSTALL_DIR}/.go-install.XXXXXX")"; then
	STAGE=""
	echo "install_go.sh: stage step failed: cannot create a staging directory under ${INSTALL_DIR}; ${GOROOT_DIR} unchanged" >&2
	exit 1
fi
STAGED_ROOT="${STAGE}/go"
BACKUP_DIR="${STAGE}/go.prior"

if ! tar -C "${STAGE}" -xzf - <&4; then
	echo "install_go.sh: extract step failed: ${TARBALL} did not extract into ${STAGE}; ${GOROOT_DIR} unchanged" >&2
	exit 1
fi
exec 4<&-

# Validate the staged tree against the pin before $HOME/go changes.
if [[ ! -r "${STAGED_ROOT}/VERSION" ]]; then
	echo "install_go.sh: validate step failed: ${STAGED_ROOT}/VERSION is missing or unreadable, expected first line \"go${GO_VERSION}\"; ${GOROOT_DIR} unchanged" >&2
	exit 1
fi
STAGED_VERSION="$(head -n1 "${STAGED_ROOT}/VERSION")"
if [[ "${STAGED_VERSION}" != "go${GO_VERSION}" ]]; then
	echo "install_go.sh: validate step failed: staged VERSION is \"${STAGED_VERSION}\", expected \"go${GO_VERSION}\"; ${GOROOT_DIR} unchanged" >&2
	exit 1
fi
# The staged binary finds its own GOROOT from its path. An exported GOROOT
# (for example $HOME/go, absent on a first install), GOFLAGS or a go.env file
# belong to the caller, not to the tree under test, so the check ignores them.
STAGED_RC=0
STAGED_OUT="$(
	unset GOROOT GOFLAGS
	GOENV=off GOTOOLCHAIN=local "${STAGED_ROOT}/bin/go" version 2>&1
)" || STAGED_RC=$?
read -r _ _ STAGED_REPORTED _ <<<"${STAGED_OUT}" || true
if [[ "${STAGED_RC}" -ne 0 || "${STAGED_REPORTED:-}" != "go${GO_VERSION}" ]]; then
	echo "install_go.sh: validate step failed: staged \`go version\` exited ${STAGED_RC} and reported \"${STAGED_OUT}\", expected \"go${GO_VERSION}\"; ${GOROOT_DIR} unchanged" >&2
	exit 1
fi

# Swap: prior GOROOT to the backup, staged tree into place, backup back on
# failure. Go's module cache writes files mode 0444 (read-only) by design; if a
# stray GOPATH-default cache ever landed under $HOME/go, chmod the tree
# writable first so removing the backup is self-healing.
# DHF-REQ: keel/requirement-222
# The EXIT trap restores the backup while SWAP_PENDING is set (restore_prior).
# DHF-REQ: keel/requirement-222 (keel/ac-1047, keel/ac-1063)
SWAP_PENDING=1
if [[ -e "${GOROOT_DIR}" || -L "${GOROOT_DIR}" ]]; then
	if [[ -d "${GOROOT_DIR}" ]]; then
		chmod -R u+w "${GOROOT_DIR}" 2>/dev/null || true
	fi
	if ! mv -T -- "${GOROOT_DIR}" "${BACKUP_DIR}"; then
		echo "install_go.sh: swap step failed: cannot move ${GOROOT_DIR} to ${BACKUP_DIR}; ${GOROOT_DIR} unchanged" >&2
		exit 1
	fi
fi
if ! mv -T -- "${STAGED_ROOT}" "${GOROOT_DIR}"; then
	echo "install_go.sh: swap step failed: cannot move ${STAGED_ROOT} to ${GOROOT_DIR}" >&2
	exit 1
fi
SWAP_PENDING=""

# Prune any auto-downloaded toolchains from previous installs so GOTOOLCHAIN=auto
# falls back to the newly installed binary first. GOPATH here is $HOME/.gopath
# (NOT $HOME/go, which is the GOROOT replaced above).
GOPATH_DIR="${GOPATH:-${HOME}/.gopath}"
CACHE_GLOB="${GOPATH_DIR}/pkg/mod/golang.org/toolchain@*"
# shellcheck disable=SC2086
if compgen -G "${CACHE_GLOB}" >/dev/null; then
	echo "Pruning auto-downloaded Go toolchains under ${GOPATH_DIR}..."
	# toolchain cache dirs are mode 0555; chmod first so rm can proceed.
	chmod -R u+w ${CACHE_GLOB} 2>/dev/null || true
	rm -rf ${CACHE_GLOB}
fi

echo ""
echo "Go installed: $("${GO_BIN}" version)"
echo ""
echo "PATH: \$HOME/go/bin is added by ~/.profile on this host — open a new shell"
echo "if 'go' does not yet resolve to ${GO_BIN}."
