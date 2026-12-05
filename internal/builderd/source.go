package builderd

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/hellwand/tasmofleet/internal/builderapi"
)

// TasmotaRepo is the upstream repository every tag is cloned from.
const TasmotaRepo = "https://github.com/arendst/Tasmota.git"

// Source makes the Tasmota tree of a release tag or of the head of the development branch available.
type Source interface {
	// Fetch creates dir (it does not exist yet) holding the tree of ref (a release tag or
	// builderapi.Development); tool output goes to log.
	Fetch(ctx context.Context, ref, dir string, log io.Writer) error
	// Commit returns the full commit hash (40 lower-case hex digits) of the tree in dir.
	Commit(ctx context.Context, dir string) (string, error)
}

// gitSource shallow-clones one tag or the head of the development branch (git clone --branch takes both). The
// ref has passed builderapi.ValidRef (it cannot start with a dash), and "--" ends the options before the URL and
// the directory anyway.
type gitSource struct {
	url    string
	runner Runner
	env    []string
}

func (g gitSource) Fetch(ctx context.Context, ref, dir string, log io.Writer) error {
	argv := []string{"git", "-c", "advice.detachedHead=false", "clone", "--quiet", "--depth", "1", "--branch", ref, "--", g.url, dir}
	return g.runner.Run(ctx, "", argv, g.env, log)
}

// commitPattern is what git rev-parse prints for HEAD (SHA-1 repository), newline included.
var commitPattern = regexp.MustCompile(`^[0-9a-f]{40}\n$`)

// maxRevParseOutput bounds what Commit keeps of git's output; a hash with its newline is 41 bytes.
const maxRevParseOutput = 4 << 10

// Commit runs git's own rev-parse in dir, so a shallow clone's branch (a symbolic or packed ref) needs no rules
// of its own here. The errors are fixed texts: git's output comes from the tree's side of the build.
func (g gitSource) Commit(ctx context.Context, dir string) (string, error) {
	var buf bytes.Buffer
	out := &cappedLog{w: &buf, max: maxRevParseOutput}
	if err := g.runner.Run(ctx, dir, []string{"git", "rev-parse", "--verify", "HEAD"}, g.env, out); err != nil {
		return "", errors.New("builderd: git rev-parse failed")
	}
	got := buf.Bytes()
	if !commitPattern.Match(got) {
		return "", errors.New("builderd: git rev-parse printed no commit hash")
	}
	return string(got[:40]), nil
}

// partialPrefix names a clone in progress; a clone that did not finish (crash, kill) is removed at startup.
const partialPrefix = ".partial-"

// srcCache keeps one clone per tag in dir and only the keep most recently used ones. Builds never compile in
// it: each build copies the tree into its own work directory, so profile code cannot change the cached tree
// through the build (it can still write to it directly; docs/security/firmware-builder.md).
type srcCache struct {
	dir  string
	keep int
	src  Source
	now  func() time.Time
}

// get returns the cached tree of tag, cloning it first when it is missing. The tag names a directory in the cache
// and goes on git's command line, so it is checked against builderapi.TagPattern here, where it is used, even though
// POST validated it: a value that matches is one path element and cannot start an option.
func (c *srcCache) get(ctx context.Context, tag string, log io.Writer) (string, error) {
	if !builderapi.TagPattern.MatchString(tag) {
		return "", errors.New("builderd: the tag is not a Tasmota release tag")
	}
	tree := filepath.Join(c.dir, tag)
	if st, err := os.Stat(tree); err == nil && st.IsDir() {
		return tree, c.touch(tree)
	}
	tmp, err := os.MkdirTemp(c.dir, partialPrefix)
	if err != nil {
		return "", err
	}
	defer func() { _ = os.RemoveAll(tmp) }() // empty after the rename; on failure it holds the partial clone
	if err := c.src.Fetch(ctx, tag, filepath.Join(tmp, "tree"), log); err != nil {
		return "", err
	}
	if err := os.Rename(filepath.Join(tmp, "tree"), tree); err != nil {
		return "", err
	}
	if err := c.touch(tree); err != nil {
		return "", err
	}
	return tree, c.prune()
}

func (c *srcCache) touch(tree string) error {
	t := c.now()
	return os.Chtimes(tree, t, t)
}

// prune removes every cached tree but the keep most recently used.
func (c *srcCache) prune() error {
	entries, err := os.ReadDir(c.dir)
	if err != nil {
		return err
	}
	type tree struct {
		name string
		used time.Time
	}
	var trees []tree
	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			return err
		}
		trees = append(trees, tree{e.Name(), info.ModTime()})
	}
	slices.SortFunc(trees, func(a, b tree) int { return b.used.Compare(a.used) })
	for _, t := range trees[min(c.keep, len(trees)):] {
		if err := os.RemoveAll(filepath.Join(c.dir, t.name)); err != nil {
			return err
		}
	}
	return nil
}

// removePartials deletes clones a previous run did not finish.
func (c *srcCache) removePartials() error {
	entries, err := os.ReadDir(c.dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), partialPrefix) {
			if err := os.RemoveAll(filepath.Join(c.dir, e.Name())); err != nil {
				return err
			}
		}
	}
	return nil
}
