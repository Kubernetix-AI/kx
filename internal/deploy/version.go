package deploy

import (
	"context"
	"strings"
	"time"

	"github.com/kubernetix-ai/kx/internal/ci"
	"github.com/kubernetix-ai/kx/internal/procenv"
	"github.com/kubernetix-ai/kx/internal/version"
)

// Tags are the tags kx pushes a build under, and the commit it is of.
type Tags struct {
	// Commit is the tag ImageTag gives.
	Commit string
	// Version is the highest version among the git tags of the commit
	// checked out (and the tag the CI run is for, when the run is for that
	// commit), without its v: "0.0.11" for v0.0.11; "" when there is none.
	Version string
	// Revision is the full commit when the build is of it as it is, else
	// "" (and Version is "" too).
	Revision string
	// CICommit is the commit the CI system names when it isn't the one
	// checked out, or when kx can't tell which one is: kx then builds and
	// tags what is checked out, and only reports this one.
	CICommit string
	// GitRefused says git declined to read the folder because another
	// user owns it (git's safe.directory), so kx couldn't tell the commit.
	GitRefused bool
}

// BuildTags returns the tags of a build of dir, always from the commit
// checked out there (git rev-parse HEAD). Version and Revision are "" when
// the folder isn't a git repository, and outside CI when it has
// uncommitted changes, since the image then isn't the tagged commit's
// code. In CI the folder is built as it is, with whatever earlier steps
// wrote into it.
func BuildTags(ctx context.Context, env ci.Env, dir string, now time.Time) Tags {
	commit, sha := imageTag(ctx, env, dir, now)
	head, refused := gitHead(ctx, dir)
	t := Tags{Commit: commit, GitRefused: refused}
	ciSHA := strings.ToLower(strings.TrimSpace(env.CommitSHA))
	if ciSHA != "" && ciSHA != head {
		t.CICommit = env.CommitSHA
	}
	if sha == "" {
		return t
	}
	var tags []string
	if env.Tag != "" && t.CICommit == "" {
		tags = append(tags, env.Tag) // the run is for this commit's tag
	}
	tags = append(tags, gitTagsAt(ctx, dir, sha)...)
	t.Version, t.Revision = highestVersion(tags), sha
	return t
}

// gitTagsAt lists the tags of commit sha in dir's repository, annotated or
// not; none when git can't tell (no repository, a shallow clone without
// tags).
func gitTagsAt(ctx context.Context, dir, sha string) []string {
	cmd := procenv.Command(ctx, "git", "tag", "--list", "--points-at="+sha)
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		return nil
	}
	return strings.Fields(string(out))
}

// highestVersion returns the highest version (in semantic versioning's
// order, version.Compare) among tags, without its v, or "" when none is a
// version (version.Parse).
func highestVersion(tags []string) string {
	best := ""
	for _, t := range tags {
		v := version.Parse(t)
		if v != "" && (best == "" || version.Compare(v, best) > 0) {
			best = v
		}
	}
	return best
}
