// depbot/snapshot/publishers.go
package snapshot

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/alexdx2/chronicle-core/gitdiff"
	"github.com/alexdx2/chronicle-core/manifest"
)

// TrustMode says how publications on chronicle/graphs/* are trusted.
type TrustMode int

const (
	// TrustAll: no publishers configured (OSS, one developer, one clone).
	// Every chain commit counts; LoadVerifier warns once.
	TrustAll TrustMode = iota
	// VerifySigned: only commits with a good SSH signature from the
	// manifest's publishers.allowed_signers count (spec §4.2).
	VerifySigned
)

// ManifestPath is where the domain manifest lives in a tree.
const ManifestPath = ".depbot/chronicle.domain.yaml"

// Verifier carries the trust configuration for one repository. Build it
// with LoadVerifier, pass GitArgs() to every git log that reads trailers,
// and Close() it to drop the temp files.
type Verifier struct {
	Mode     TrustMode
	Source   string   // ref the manifest was read from ("" in TrustAll)
	Warnings []string // human-readable, for doctor / CLI output

	dir         string
	allowedPath string
	revokedPath string
}

// Environment variables that name the origin default branch for a clone that
// does not record it. A CI clone is made with git init + git fetch, so it has
// no refs/remotes/origin/HEAD; the CI system knows the branch and says it here.
const (
	// EnvDefaultBranch is set by the operator, for any CI system.
	EnvDefaultBranch = "CHRONICLE_DEFAULT_BRANCH"
	// EnvCIDefaultBranch is predefined by GitLab CI in every job.
	EnvCIDefaultBranch = "CI_DEFAULT_BRANCH"
)

// DefaultBranchRef is the ref whose manifest is the trust authority: the
// branch origin/HEAD points to, else the branch the environment names
// (CHRONICLE_DEFAULT_BRANCH, then CI_DEFAULT_BRANCH), else
// refs/remotes/origin/main, else refs/heads/main, else HEAD. The working tree
// is never the authority. The HEAD fallback is allowed only when the
// repository has no origin remote; with an origin but no resolvable default it
// is an error (fail closed), never a silent fall back to local state. A branch
// the environment names must be fetched: when it is not, that is an error too,
// and origin/main is not tried in its place (a repository whose default is
// master may also carry a branch called main, which is not the authority).
func DefaultBranchRef(repoRoot string) (string, error) {
	if out, err := runGit(repoRoot, "symbolic-ref", "-q", "refs/remotes/origin/HEAD"); err == nil {
		if ref := strings.TrimSpace(out); strings.HasPrefix(ref, "refs/remotes/origin/") {
			return ref, nil
		}
	}
	_, originErr := runGit(repoRoot, "remote", "get-url", "origin")
	hasOrigin := originErr == nil
	if hasOrigin {
		for _, name := range []string{EnvDefaultBranch, EnvCIDefaultBranch} {
			branch := strings.TrimSpace(os.Getenv(name))
			if branch == "" {
				continue
			}
			ref := "refs/remotes/origin/" + branch
			if !refExists(repoRoot, ref) {
				return "", fmt.Errorf("snapshot: %s names the default branch %q, but %s is not in %s: fetch it (git fetch origin %s)", name, branch, ref, repoRoot, branch)
			}
			return ref, nil
		}
	}
	if refExists(repoRoot, "refs/remotes/origin/main") {
		return "refs/remotes/origin/main", nil
	}
	if hasOrigin {
		return "", fmt.Errorf("snapshot: cannot determine origin default branch for %s: run git remote set-head origin -a, or set %s (GitLab CI sets %s by itself)", repoRoot, EnvDefaultBranch, EnvCIDefaultBranch)
	}
	if refExists(repoRoot, "refs/heads/main") {
		return "refs/heads/main", nil
	}
	return "HEAD", nil
}

// refExists says whether exactly this ref is in the repository. rev-parse is
// not the question to ask: for a name that is not a ref it goes on guessing
// (refs/tags/<name>, refs/heads/<name>, ...), so a tag that merely spells
// "refs/remotes/origin/main" would answer for a branch that was never fetched.
func refExists(repoRoot, ref string) bool {
	_, err := runGit(repoRoot, "show-ref", "--verify", "--quiet", "--", ref)
	return err == nil
}

// trustCommit is the commit the trust authority ref points to, resolved
// without git's name guessing (see refExists): the manifest is then read from
// that commit id, never from a name that could mean something else.
func trustCommit(repoRoot, ref string) (string, error) {
	if ref != "HEAD" && !refExists(repoRoot, ref) {
		return "", fmt.Errorf("%s is not a ref in %s", ref, repoRoot)
	}
	out, err := runGit(repoRoot, "rev-parse", "--verify", "-q", "--end-of-options", ref+"^{commit}")
	if err != nil {
		return "", err
	}
	commit := strings.TrimSpace(out)
	if commit == "" {
		return "", fmt.Errorf("%s resolves to nothing", ref)
	}
	return commit, nil
}

// LoadVerifier reads publishers from the manifest at DefaultBranchRef.
// Only a manifest that is cleanly absent from a resolved default ref, or one
// without publishers, yields TrustAll. Every other failure is an error.
func LoadVerifier(repoRoot string) (*Verifier, error) {
	ref, err := DefaultBranchRef(repoRoot)
	if err != nil {
		return nil, err
	}
	commit, err := trustCommit(repoRoot, ref)
	if err != nil {
		return nil, fmt.Errorf("snapshot: LoadVerifier: default branch %s does not resolve: %w", ref, err)
	}
	// The commit exists, so ls-tree succeeding with empty output means the
	// path is absent; any ls-tree failure is a real git error.
	listed, err := runGit(repoRoot, "ls-tree", "--name-only", commit, "--", ManifestPath)
	if err != nil {
		return nil, fmt.Errorf("snapshot: LoadVerifier: look up %s at %s: %w", ManifestPath, ref, err)
	}
	if strings.TrimSpace(listed) == "" {
		return &Verifier{Mode: TrustAll, Warnings: []string{
			fmt.Sprintf("no %s at %s: trusting every chronicle/graphs/* commit (configure publishers for a team)", ManifestPath, ref)}}, nil
	}
	data, err := gitdiff.Show(repoRoot, commit, ManifestPath)
	if err != nil {
		return nil, fmt.Errorf("snapshot: LoadVerifier: %w", err)
	}
	man, err := manifest.Load(data)
	if err != nil {
		return nil, fmt.Errorf("snapshot: LoadVerifier: manifest at %s: %w", ref, err)
	}
	if !man.HasPublishers() {
		return &Verifier{Mode: TrustAll, Warnings: []string{
			fmt.Sprintf("manifest at %s has no publishers: trusting every chronicle/graphs/* commit (configure publishers for a team)", ref)}}, nil
	}
	dir, err := os.MkdirTemp("", "chronicle-signers-")
	if err != nil {
		return nil, fmt.Errorf("snapshot: LoadVerifier: %w", err)
	}
	v := &Verifier{Mode: VerifySigned, Source: ref, dir: dir}
	v.allowedPath = filepath.Join(dir, "allowed_signers")
	if err := os.WriteFile(v.allowedPath, []byte(man.Publishers.AllowedSigners), 0o600); err != nil {
		v.Close()
		return nil, fmt.Errorf("snapshot: LoadVerifier: %w", err)
	}
	if strings.TrimSpace(man.Publishers.Revoked) != "" {
		v.revokedPath = filepath.Join(dir, "revoked")
		if err := os.WriteFile(v.revokedPath, []byte(man.Publishers.Revoked), 0o600); err != nil {
			v.Close()
			return nil, fmt.Errorf("snapshot: LoadVerifier: %w", err)
		}
	}
	return v, nil
}

// GitArgs returns the -c options that make %G? verify SSH signatures against
// the publishers list. nil in TrustAll (git never touches signatures).
func (v *Verifier) GitArgs() []string {
	if v == nil || v.Mode != VerifySigned {
		return nil
	}
	args := []string{"-c", "gpg.ssh.allowedSignersFile=" + v.allowedPath}
	if v.revokedPath != "" {
		args = append(args, "-c", "gpg.ssh.revocationFile="+v.revokedPath)
	}
	return args
}

// Trusted says whether p counts as a publication under this trust mode.
func (v *Verifier) Trusted(p Publication) bool {
	if v == nil || v.Mode == TrustAll {
		return true
	}
	return p.Signature == SigGood
}

// Close removes the temp files. Safe on nil and on TrustAll verifiers.
func (v *Verifier) Close() {
	if v != nil && v.dir != "" {
		_ = os.RemoveAll(v.dir)
		v.dir = ""
	}
}
