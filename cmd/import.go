package cmd

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/kubernetix-ai/kx/internal/api"
	"github.com/kubernetix-ai/kx/internal/ci"
	"github.com/kubernetix-ai/kx/internal/config"
	"github.com/kubernetix-ai/kx/internal/deploy"
	"github.com/kubernetix-ai/kx/internal/importfile"
	"github.com/kubernetix-ai/kx/internal/kxerr"
	"github.com/kubernetix-ai/kx/internal/ui"
	"github.com/kubernetix-ai/kx/internal/uuid"
	"github.com/kubernetix-ai/kx/internal/version"
)

// kx import turns a Kubernetes file into a new app. Kubernetix reads the
// file (the preview), kx shows what it would create, and only then, when
// the person says yes (or --yes), creates the file's secrets, the app, and
// deploys it.
//
// Secret values, whether read from the file, from --secret or typed at the
// prompt, stay in this run's memory and go in one request only: the one
// that saves each secret. They are never printed, written to a file, or
// put in any other request. The preview gets the file as it is, because
// Kubernetix reads it there; kx proves that it read the same value as
// Kubernetix with a keyed check (D21) before it saves one.

func init() { register(newImportCmd) }

type importOpts struct {
	app        string
	set        []string
	secret     []string
	leaveEmpty []string
	yes        bool
	dryRun     bool
	open       bool
	noWait     bool
	timeout    string
}

func newImportCmd(a *App) *cobra.Command {
	var o importOpts
	cmd := &cobra.Command{
		Use:     "import FILE|-",
		Short:   "Create an app from a Kubernetes file",
		GroupID: groupMore,
		Long: `Show what Kubernetix would create from a Kubernetes file (a Deployment with its Service,
ConfigMaps and Secrets; YAML or JSON), then ask before creating the app and deploying it.
Every part of the file gets a line: imported, changed to fit, needs input, not used, not
supported, or not imported (one app at a time). - reads the file from standard input.

In CI, or when the file comes from standard input, kx only shows what it would create;
add --yes to create and deploy it. A value the app needs comes from --set KEY=VALUE, or
for a secret from --secret NAME, which reads $NAME from kx's own environment, so it never
appears on the command line; --leave-empty NAME deploys without it. kx never prints a
secret's value, and saves the file's secrets only when it creates the app.`,
		Example: `  kx import k8s.yaml                     show what Kubernetix would create, then ask before creating it
  kx import k8s.yaml --app web --yes     create the app web from the file and deploy it, without asking
  cat k8s.yaml | kx import - --dry-run   only show what Kubernetix would create
  kx import k8s.yaml --yes --secret STRIPE_KEY --set env.LOG_LEVEL=info`,
		Args: usageArgs(0, 1, "a file"),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runImport(cmd.Context(), a, cmd, o, args)
		},
	}
	f := cmd.Flags()
	f.StringVar(&o.app, "app", "", "the `workload` in the file to create the app from (default: the one Kubernetix picks)")
	f.StringArrayVar(&o.set, "set", nil, "change or fill in a setting: name, image, port, size, replicas, command, args or env.NAME (`KEY=VALUE`)")
	f.StringArrayVar(&o.secret, "secret", nil, "save the secret `NAME` with the value of $NAME in kx's environment")
	f.StringArrayVar(&o.leaveEmpty, "leave-empty", nil, "create the app without the secret or value `NAME`, to add it later")
	f.BoolVarP(&o.yes, "yes", "y", false, "create the app and deploy it without asking")
	f.BoolVar(&o.dryRun, "dry-run", false, "only show what Kubernetix would create")
	f.BoolVar(&o.open, "open", false, "finish in the dashboard, on Review")
	f.BoolVar(&o.noWait, "no-wait", false, "start the deploy and return without waiting for it to go live")
	f.StringVar(&o.timeout, "timeout", defaultTimeout, "how long to wait for the deploy to go live, like 18m or `1h`")
	return cmd
}

// importRun is one kx import.
type importRun struct {
	a *App
	s *Session
	p *ui.Printer
	o importOpts
	c *api.Client

	who     *api.WhoAmI
	org     string
	cfg     *api.ImportConfig
	timeout time.Duration

	file  string // the FILE argument; "-" is standard input
	text  string // the file, checked, its UTF-8 BOM dropped
	size  int    // the file's size in bytes, as read
	input string // "file" or "stdin"

	importID string
	key      []byte // the check key: this run only, memory only
	pv       *api.ImportPreview
	chosen   *api.ImportCandidate
	rows     []api.ImportRow // the chosen app's rows, then the rest of the file's, with kx's own changes
	parsed   *importfile.File

	// What the person gave: --set values (by key), --secret values (by
	// NAME, read from kx's environment) and --leave-empty names.
	sets        map[string]string
	flagSecrets map[string]string
	leave       map[string]bool
	leftSecrets map[string]bool // by save_as: never saved

	proposal map[string]any     // the server's POST /apps body for the chosen app
	env      map[string]string  // the app's environment values, filled in
	secrets  map[string]string  // secret values by save_as: memory only
	needs    []*importNeed      // inputs the app needs, in row order
	created  *importCreatedJSON // set once the app was created and deployed

	interactive bool
}

// importNeed is one input the chosen app needs (a row's params.input).
type importNeed struct {
	key    string // image, command, args, env.NAME or secret.NAME
	code   string
	line   int
	secret *api.ImportSecret // for secret.NAME
	given  bool              // a value came from a flag or the prompt
	left   bool              // left out (--leave-empty, or the prompt)
	from   string            // the --secret name the value came from
}

func (n *importNeed) isSecret() bool { return strings.HasPrefix(n.key, "secret.") }

// name is the need's name as flags take it: the secret's or variable's
// name, or the key itself.
func (n *importNeed) name() string {
	if after, ok := strings.CutPrefix(n.key, "secret."); ok {
		return after
	}
	if after, ok := strings.CutPrefix(n.key, "env."); ok {
		return after
	}
	return n.key
}

// cantSave reports a secret this token can't save at all.
func (n *importNeed) cantSave() bool {
	return n.code == "secret.token_cannot_save" || n.code == "secret.needs_admin"
}

func (n *importNeed) open() bool { return !n.given && !n.left }

func runImport(ctx context.Context, a *App, cmd *cobra.Command, o importOpts, args []string) error {
	r := &importRun{a: a, o: o}
	if err := r.checkFlags(); err != nil {
		return err
	}
	if len(args) == 1 {
		r.file = args[0]
	}
	s, err := a.newAppSession(cmd)
	if err != nil {
		return err
	}
	r.s, r.p = s, s.P
	if o.open && s.CI.IsCI {
		return &kxerr.Usage{What: "kx import --open opens the dashboard, which CI can't do.", Fix: "Run kx import without --open, and add --yes to create the app."}
	}
	if r.file == "" {
		if r.p.InTTY {
			return &kxerr.Usage{What: "kx import needs a file: kx import k8s.yaml, or - to read standard input.", Fix: "See examples: kx import --help"}
		}
		r.file = "-"
	}
	r.input = "file"
	if r.file == "-" {
		r.input = "stdin"
	}
	r.interactive = r.p.InTTY && r.p.TTY && !s.CI.IsCI && r.file != "-" && !o.yes
	if err := r.readFlagSecrets(); err != nil {
		return err
	}

	if err := r.checkToken(ctx); err != nil {
		return err
	}
	if err := r.handshake(ctx); err != nil {
		return err
	}
	if err := r.readFile(); err != nil {
		return err
	}
	r.notice()
	if err := r.preview(ctx); err != nil {
		return err
	}
	if err := r.choose(ctx); err != nil {
		return err
	}
	if o.open {
		return r.handOff(ctx)
	}
	if err := r.prepare(); err != nil {
		return err
	}
	r.show()
	return r.finish(ctx)
}

// ---------------------------------------------------------------------------
// Flags
// ---------------------------------------------------------------------------

func (r *importRun) checkFlags() error {
	o := r.o
	switch {
	case o.yes && o.dryRun:
		return &kxerr.Usage{What: "--yes creates the app and --dry-run only shows it, so they can't be used together.", Fix: "Run: kx import k8s.yaml --dry-run"}
	case o.open && (len(o.set) > 0 || len(o.secret) > 0 || len(o.leaveEmpty) > 0):
		return &kxerr.Usage{What: "With --open you make changes in the dashboard, so it can't be used with --set, --secret or --leave-empty.", Fix: "Run: kx import k8s.yaml --open"}
	case o.open && (o.yes || o.dryRun):
		return &kxerr.Usage{What: "--open finishes in the dashboard, so it can't be used with --yes or --dry-run.", Fix: "Run: kx import k8s.yaml --open"}
	}
	t, err := parseTimeout("kx import", o.timeout)
	if err != nil {
		return err
	}
	r.timeout = t
	if r.sets, err = parseImportSets(o.set); err != nil {
		return err
	}
	if r.leave, err = parseImportNames("leave-empty", o.leaveEmpty); err != nil {
		return err
	}
	return nil
}

// importEnvNameRe is the platform's rule for a variable's name.
var importEnvNameRe = regexp.MustCompile(`^[-._a-zA-Z][-._a-zA-Z0-9]{0,252}$`)

// importSizeRe is what a size's id looks like (small, medium-cpu).
var importSizeRe = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)

// importNameRe is what --leave-empty takes: a secret's or variable's name,
// secret.NAME, env.NAME, command or args.
var importNameRe = regexp.MustCompile(`^[-._a-zA-Z0-9]{1,260}$`)

const setExample = "Run: kx import k8s.yaml --set name=web --set env.LOG_LEVEL=info"

// parseImportSets reads --set KEY=VALUE. No message repeats a value, nor a
// key kx doesn't know: either may be a secret typed in the wrong place.
func parseImportSets(list []string) (map[string]string, error) {
	out := map[string]string{}
	for _, kv := range list {
		k, v, ok := strings.Cut(kv, "=")
		switch {
		case !ok:
			return nil, &kxerr.Usage{What: "kx import --set takes KEY=VALUE (kx doesn't show what it was given: it may be a secret).", Fix: setExample}
		case strings.HasPrefix(k, "secret."):
			return nil, &kxerr.Usage{What: "--set doesn't take secrets (kx doesn't show the value): a value on the command line stays in your shell history.", Fix: "Put it in an environment variable and use --secret NAME, which reads $NAME."}
		case k == "name", k == "image", k == "port", k == "size", k == "replicas", k == "command", k == "args":
		case strings.HasPrefix(k, "env.") && importEnvNameRe.MatchString(strings.TrimPrefix(k, "env.")):
		default:
			return nil, &kxerr.Usage{What: "kx import --set changes name, image, port, size, replicas, command, args or env.NAME (kx doesn't show what it was given).", Fix: setExample}
		}
		if _, dup := out[k]; dup {
			return nil, &kxerr.Usage{What: "--set " + k + " is given twice.", Fix: "Give each setting once."}
		}
		if err := checkImportSet(k, v); err != nil {
			return nil, err
		}
		out[k] = v
	}
	return out, nil
}

func checkImportSet(k, v string) error {
	bad := func(what, example string) error {
		return &kxerr.Usage{What: "--set " + k + " takes " + what + " (kx doesn't show what it was given).", Fix: "Run: kx import k8s.yaml --set " + k + "=" + example}
	}
	n, numErr := strconv.Atoi(v)
	switch k {
	case "name":
		if !config.ValidAppName(v) {
			return bad("an app name: lowercase letters, digits and single hyphens, up to 63 characters", "web")
		}
	case "image":
		if !imageRefRe.MatchString(v) {
			return bad("an image name", "ghcr.io/acme/web:1.4.2")
		}
	case "port":
		if numErr != nil || n < 1 || n > 65535 {
			return bad("a port number from 1 to 65535", "8080")
		}
	case "replicas":
		if numErr != nil || n < 1 || n > 1000 {
			return bad("a number of replicas from 1", "2")
		}
	case "size":
		if !importSizeRe.MatchString(v) {
			return bad("a size, like small", "small")
		}
	case "command", "args":
		if len(strings.Fields(v)) == 0 {
			return bad("words separated by spaces", `"node server.js"`)
		}
	default:
		if len(v) > maxEnvValue {
			return tooLarge("--set "+k, "has", len(v))
		}
	}
	return nil
}

// parseImportNames reads the names given to --secret or --leave-empty.
func parseImportNames(flag string, list []string) (map[string]bool, error) {
	out := map[string]bool{}
	for _, n := range list {
		if mayBeSecret(n) {
			return nil, &kxerr.Usage{What: nameValueGiven("kx import --" + flag), Fix: "See examples: kx import --help"}
		}
		if !importNameRe.MatchString(n) {
			return nil, &kxerr.Usage{What: "kx import --" + flag + " takes a name, like STRIPE_KEY (kx doesn't show what it was given).", Fix: "See examples: kx import --help"}
		}
		if out[n] {
			return nil, &kxerr.Usage{What: "--" + flag + " " + n + " is given twice.", Fix: "Give each name once."}
		}
		out[n] = true
	}
	return out, nil
}

// readFlagSecrets reads each --secret NAME from kx's environment, before
// anything is sent, so a missing one stops the run first.
func (r *importRun) readFlagSecrets() error {
	names, err := parseImportNames("secret", r.o.secret)
	if err != nil {
		return err
	}
	r.flagSecrets = map[string]string{}
	for n := range names {
		name := strings.TrimPrefix(n, "secret.")
		if !envNameRe.MatchString(name) {
			return &kxerr.Usage{What: "kx import --secret takes the name of a variable in kx's environment, like STRIPE_KEY.", Fix: "Run: STRIPE_KEY=... kx import k8s.yaml --secret STRIPE_KEY"}
		}
		if r.leave[name] || r.leave[n] {
			return &kxerr.Usage{What: name + " is given to both --secret and --leave-empty.", Fix: "Give it to one of them."}
		}
		v := r.a.Getenv(name)
		if v == "" {
			return &kxerr.Usage{What: "--secret " + name + " reads $" + name + ", which is empty or not set.", Fix: "Set " + name + " in kx's environment (in CI, from a secret), then run kx import again."}
		}
		r.flagSecrets[name] = v
	}
	return nil
}

// ---------------------------------------------------------------------------
// Before the upload
// ---------------------------------------------------------------------------

// checkToken stops before anything is uploaded when the token can't do
// what was asked: every import needs Deploy; creating an app needs a token
// for the whole organization that can also read it.
func (r *importRun) checkToken(ctx context.Context) error {
	c, err := r.s.Client(ctx)
	if err != nil {
		return err
	}
	r.c = c
	if r.who, err = r.s.WhoAmI(ctx); err != nil {
		return err
	}
	if r.org, err = r.s.Org(ctx); err != nil {
		return err
	}
	t := r.who.Token
	if t == nil {
		return nil
	}
	if !t.Can(api.PermDeploy) {
		return &kxerr.TokenLacks{Permissions: []string{api.PermDeploy}, Source: r.s.Cfg.TokenSource, Org: r.org, Command: "kx import"}
	}
	if r.o.yes {
		return r.canCreate()
	}
	return nil
}

// canCreate checks that the token may create and follow an app.
func (r *importRun) canCreate() error {
	t := r.who.Token
	if t == nil {
		return nil
	}
	if t.AppScoped() {
		return &kxerr.AppTokenCreate{TokenApp: t.AppName, Source: r.s.Cfg.TokenSource, Org: r.org}
	}
	if !t.Can(api.PermRead) && !r.o.noWait {
		return &kxerr.TokenLacks{Permissions: []string{api.PermRead}, Source: r.s.Cfg.TokenSource, Org: r.org, Command: "kx import"}
	}
	return nil
}

// defaultMaxBytes is the importer's limit when the server doesn't say.
const defaultMaxBytes = 262144

// handshake asks Kubernetix whether it imports files for this
// organization, and from this kx (D22).
func (r *importRun) handshake(ctx context.Context) error {
	cfg, err := r.c.ImportConfig(ctx)
	var apiErr *api.Error
	if errors.As(err, &apiErr) && apiErr.Status == 404 {
		// A Kubernetix from before the importer.
		return &kxerr.ImportNotAvailable{Org: r.org}
	}
	if err != nil {
		return err
	}
	if !cfg.Enabled {
		return &kxerr.ImportNotAvailable{Org: r.org}
	}
	if importTooOld(version.Get().Version, cfg.CLIMinVersion) {
		return &kxerr.ImportNotAvailable{Org: r.org, TooOld: true, MinVersion: version.Parse(cfg.CLIMinVersion)}
	}
	if r.o.open && cfg.HandoffMinutes <= 0 {
		return &kxerr.ImportNotAvailable{Org: r.org, Open: true}
	}
	if cfg.MaxBytes <= 0 {
		cfg.MaxBytes = defaultMaxBytes
	}
	r.cfg = cfg
	return nil
}

// importTooOld reports whether this kx (mine) is older than min, the oldest
// kx the importer takes, comparing versions as numbers. A min that isn't a
// version, or a kx without one (a build without a version, "dev"), skips
// the check: the server decides. So does a kx built from a commit that has
// no tag, which Go stamps with a version just after the last tag
// (1.3.1-0.20261223005647-00bad4a9c2a2): it is newer than that release by
// an unknown amount, and it is how every pull request's kx is built.
func importTooOld(mine, min string) bool {
	m, n := version.Parse(mine), version.Parse(min)
	return m != "" && n != "" && !untaggedBuildRe.MatchString(m) && version.Compare(m, n) < 0
}

// untaggedBuildRe matches the end of the version Go gives a build from a
// commit without a tag: a 14-digit time and 12 hex digits of the commit.
var untaggedBuildRe = regexp.MustCompile(`(^|[-.])[0-9]{14}-[0-9a-f]{12}$`)

// readFile reads the file (or standard input) up to the importer's limit
// and checks it as the dashboard does: nothing that isn't UTF-8 text
// leaves the computer.
func (r *importRun) readFile() error {
	limit := r.cfg.MaxBytes
	var b []byte
	if r.file == "-" {
		var err error
		b, err = io.ReadAll(io.LimitReader(r.a.Stdin, int64(limit)+1))
		if err != nil {
			return &kxerr.Usage{What: "kx couldn't read the file from standard input.", Fix: "Run: kx import - < k8s.yaml"}
		}
	} else {
		name := r.file
		if mayBeSecret(name) {
			name = "the path kx import was given (kx doesn't show it: it may be a secret)"
		}
		path := r.a.inDir(r.file)
		fi, err := os.Stat(path)
		switch {
		case err != nil:
			return &kxerr.Usage{What: "There's no file at " + name + ".", Fix: "Check the path, then run kx import again."}
		case fi.IsDir():
			return &kxerr.Usage{What: "kx import reads a file, and " + name + " is a folder.", Fix: "Name the file: kx import k8s.yaml"}
		}
		f, err := os.Open(path) //nolint:gosec // G304: the file the person named
		if err != nil {
			return &kxerr.Usage{What: "kx can't read " + name + ".", Fix: "Check the file's permissions, then run kx import again."}
		}
		defer f.Close()
		if b, err = io.ReadAll(io.LimitReader(f, int64(limit)+1)); err != nil {
			return &kxerr.Usage{What: "kx can't read " + name + ".", Fix: "Check the file, then run kx import again."}
		}
	}
	text, code := importfile.Check(b, limit)
	if code != "" {
		return importUnreadable(api.ImportReadError{Code: code}, limit)
	}
	r.text, r.size = text, len(b)
	return nil
}

func importUnreadable(e api.ImportReadError, limit int) error {
	what, fix := readProblem(e, limit)
	return &kxerr.Usage{Code: "import_unreadable", What: what, Fix: fix}
}

// importNotice is what Kubernetix keeps of the file (ux.md:20, :418).
const importNotice = "We keep a copy of this file to improve import, with secret and environment variable values removed."

// handoffNotice is the line --open adds (D25), the dashboard's HANDOFF_NOTICE.
const handoffNotice = "With --open, these settings (never secret values) are kept for %d minutes so the dashboard can open them."

// notice says what Kubernetix keeps, on every run, before the upload.
func (r *importRun) notice() {
	line := importNotice
	if days := r.cfg.RetentionDays; days > 0 {
		line += fmt.Sprintf(" We delete it after %d days.", days)
	}
	r.p.Info("%s", line)
	if r.o.open {
		r.p.Info(handoffNotice, r.cfg.HandoffMinutes)
	}
}

// ---------------------------------------------------------------------------
// The preview
// ---------------------------------------------------------------------------

func (r *importRun) preview(ctx context.Context) error {
	var err error
	if r.importID, err = uuid.V4(); err != nil {
		return err
	}
	r.key = make([]byte, 32)
	if _, err := rand.Read(r.key); err != nil {
		return err
	}
	var handoff *api.ImportHandoff
	if r.o.open && r.o.app != "" {
		handoff = &api.ImportHandoff{Candidate: r.o.app}
	}
	pv, err := r.send(ctx, handoff)
	if err != nil {
		return err
	}
	r.pv = pv
	if pv.Result == "ok" {
		return nil
	}
	e := api.ImportReadError{Code: pv.Result}
	if pv.Error != nil {
		e = *pv.Error
	}
	r.offer(nil)
	if e.Code == "read.helm" || e.Code == "read.compose" {
		// Readable, but not something kx imports: the offer is for these.
		what, fix := readProblem(e, r.cfg.MaxBytes)
		return &kxerr.Usage{Code: "import_nothing_to_import", What: what, Fix: fix}
	}
	return importUnreadable(e, r.cfg.MaxBytes)
}

// send posts the file. A preview is safe to repeat (the same import ID
// replaces it), so it goes with an idempotency key, which lets kx's client
// retry it while the importer is busy.
func (r *importRun) send(ctx context.Context, handoff *api.ImportHandoff) (*api.ImportPreview, error) {
	key, err := uuid.V4()
	if err != nil {
		return nil, err
	}
	pv, err := r.c.PreviewImport(ctx, api.ImportPreviewRequest{
		ImportID: r.importID, Text: r.text, Entry: "cli", Input: r.input,
		CheckKey: base64.RawURLEncoding.EncodeToString(r.key), Handoff: handoff,
	}, key)
	var apiErr *api.Error
	if errors.As(err, &apiErr) && apiErr.Status == 404 {
		// Importing was turned off since the handshake.
		return nil, &kxerr.ImportNotAvailable{Org: r.org}
	}
	return pv, err
}

// choose picks the app to create: --app, the only one, or the person's
// choice on a terminal.
func (r *importRun) choose(ctx context.Context) error {
	var importable []*api.ImportCandidate
	for i := range r.pv.Candidates {
		if c := &r.pv.Candidates[i]; c.Importable {
			importable = append(importable, c)
		}
	}
	names := func() string {
		var out []string
		for _, c := range importable {
			out = append(out, candidateName(c))
		}
		return joinAnd(out)
	}
	switch {
	case len(importable) == 0:
		return r.nothingToImport()
	case r.o.app != "":
		var match []*api.ImportCandidate
		for i := range r.pv.Candidates {
			if c := &r.pv.Candidates[i]; c.Name == r.o.app {
				match = append(match, c)
			}
		}
		switch {
		case len(match) == 0:
			return &kxerr.Usage{Code: "import_choose_app", What: "This file has no app called " + r.o.app + ".", Fix: "Choose one of " + names() + " with --app NAME."}
		case len(match) > 1:
			return &kxerr.Usage{Code: "import_choose_app", What: fmt.Sprintf("This file has %d workloads called %s.", len(match), r.o.app), Fix: "Keep the one you want in the file, then run kx import again."}
		case !match[0].Importable:
			return &kxerr.Usage{Code: "import_choose_app", What: r.o.app + " in this file is a " + match[0].Kind + ", which can't be imported.", Fix: "Choose one of " + names() + " with --app NAME."}
		}
		r.chosen = match[0]
	case len(importable) == 1:
		r.chosen = importable[0]
	case !r.interactive:
		return &kxerr.Usage{Code: "import_choose_app", What: fmt.Sprintf("This file has %d apps: %s.", len(importable), names()), Fix: "Choose one with --app NAME."}
	default:
		options := make([]string, len(importable))
		def := 0
		for i, c := range importable {
			options[i] = fmt.Sprintf("%s (%s, line %d)", candidateName(c), c.Kind, c.Line)
			if c.Default {
				def = i
			}
		}
		i, err := r.p.Choose(ctx, "Start with one app:", options, def)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return &kxerr.Usage{Code: "import_choose_app", What: fmt.Sprintf("This file has %d apps: %s.", len(importable), names()), Fix: "Choose one with --app NAME."}
		}
		r.chosen = importable[i]
	}
	return nil
}

func candidateName(c *api.ImportCandidate) string {
	if c.Name == "" {
		return fmt.Sprintf("the %s on line %d", c.Kind, c.Line)
	}
	return c.Name
}

// workloadLabels are the labels of the rows a workload that isn't an app
// gets (codes.generated.json).
var workloadLabels = map[string]string{
	"workload.statefulset": "not_supported", "workload.daemonset": "not_supported",
	"workload.job": "not_supported", "workload.cronjob": "not_supported",
}

// nothingToImport explains a file without an app kx can create: a row per
// workload it has, the offer, and exit 2.
func (r *importRun) nothingToImport() error {
	var rows []api.ImportRow
	for _, c := range r.pv.Candidates {
		if c.Reason != "" {
			rows = append(rows, api.ImportRow{Code: c.Reason, Label: or(workloadLabels[c.Reason], "not_supported"), Line: c.Line, Params: map[string]any{"name": c.Name}})
		}
	}
	if len(rows) > 0 && !r.a.jsonOut {
		r.rows = rows
		r.table(copyCtx{plan: r.pv.Plan.Name}, "")
	}
	r.offer(rows)
	what := "There's no app to create in this file."
	if kinds := r.pv.Summary.Kinds; len(kinds) > 0 {
		var safe []string
		for _, k := range kinds {
			if k = ui.CleanField(k); k != "" && !mayBeSecret(k) {
				safe = append(safe, k)
			}
		}
		if len(safe) > 0 {
			what = "There's no app to create in this file: it has " + joinAnd(safe) + "."
		}
	}
	return &kxerr.Usage{Code: "import_nothing_to_import", What: what, Fix: "An app comes from a Deployment (or a Pod, ReplicaSet or Argo Rollout): add one, then run kx import again."}
}

// ---------------------------------------------------------------------------
// The chosen app
// ---------------------------------------------------------------------------

// prepare reads the chosen app's proposal, fills in the environment values
// Kubernetix hides from tokens, checks the file's secret values, and lists
// the inputs the app still needs, with what the flags give.
func (r *importRun) prepare() error {
	c := r.chosen
	r.rows = append([]api.ImportRow{}, c.Rows...)
	r.secrets = map[string]string{}
	if err := r.decodeProposal(); err != nil {
		return err
	}
	if f, err := importfile.Parse(r.text); err == nil {
		r.parsed = f
	}
	r.fillEnv() // its rows go with the app's own
	r.rows = append(r.rows, c.OtherRows...)
	r.checkSecrets()
	r.listNeeds()
	if err := r.applyFlags(); err != nil {
		return err
	}
	r.applyToRows()
	return nil
}

// setRowPrefix is the code prefix of the row a --set key replaces.
var setRowPrefix = map[string]string{"name": "name.", "image": "image.", "port": "port.", "size": "size.", "replicas": "replicas.", "command": "command.", "args": "command."}

// applyToRows makes the rows say what kx will create with this run's
// flags, not only what the file says: a --set value replaces its row, a
// secret from --secret is no longer "needs input", and what --leave-empty
// names is shown as left empty. When the token can't save secrets, the
// file's Secret objects say so too, instead of "saved when you deploy".
// Rows never hold a value from --set env.NAME or a secret.
func (r *importRun) applyToRows() {
	cantSave := ""
	for _, n := range r.needs {
		if n.cantSave() && cantSave != "secret.needs_admin" {
			cantSave = n.code
		}
	}
	for i := range r.rows {
		row := &r.rows[i]
		p := rowParams(row.Params)
		switch {
		case row.Code == "object.secret_env" && cantSave != "":
			r.rewriteRow(row, "object.secret_env_not_saved", "not_imported_now", map[string]any{"why": cantSave})
		case strings.HasPrefix(row.Code, "secret."):
			saveAs := or(p.s("save_as"), p.s("env_var"))
			n := r.need("secret." + saveAs)
			switch {
			case saveAs == "":
			case r.secretLeft(saveAs) || (n != nil && n.left):
				r.rewriteRow(row, "secret.left_empty", "not_used", map[string]any{"name": saveAs})
			case n != nil && n.given && row.Label == "needs_input":
				r.rewriteRow(row, "secret.from_flag", "imported", map[string]any{"save_as": saveAs, "from": or(n.from, saveAs)})
			}
		case row.Label == "needs_input" && p.s("input") != "":
			if n := r.need(p.s("input")); n != nil && n.left {
				r.rewriteRow(row, "input.left_empty", "not_used", map[string]any{"name": n.name()})
			}
		}
	}
	for _, k := range sortedKeys(r.sets) {
		v := r.sets[k]
		params := map[string]any{"flag": k}
		code, at := "", -1
		if name, ok := strings.CutPrefix(k, "env."); ok {
			code, params["name"] = "env.set", name
			for i := range r.rows {
				if p := rowParams(r.rows[i].Params); p.s("input") == k && strings.HasPrefix(r.rows[i].Code, "env.") {
					at = i
					break
				}
			}
		} else {
			prefix := setRowPrefix[k]
			if prefix == "" {
				continue
			}
			code = strings.TrimSuffix(prefix, ".") + ".set"
			switch k {
			case "name":
				params["used"] = v
			case "image":
				params["image"] = v
			case "port":
				params["port"] = v
			case "size":
				params["used_size"] = v
			case "replicas":
				params["used"] = v
			default:
				params["field"] = k
			}
			for i := range r.rows {
				row := r.rows[i]
				if !strings.HasPrefix(row.Code, prefix) || rowCreates(row, "") == "-" {
					continue
				}
				// The command and the arguments share rows: replace only a
				// row about this one (command.imported is about both, and
				// stays).
				if prefix == "command." && rowParams(row.Params).s("field") != k {
					continue
				}
				at = i
				break
			}
		}
		row := api.ImportRow{Field: strings.SplitN(k, ".", 2)[0]}
		if at >= 0 {
			row = r.rows[at]
		}
		r.rewriteRow(&row, code, "changed", params)
		if at >= 0 {
			r.rows[at] = row
			continue
		}
		// No row to replace: put it after the last row of its kind (the
		// app's other variables, the file's command), or after the last
		// row that creates something.
		last, lastSame := -1, -1
		same := strings.SplitN(code, ".", 2)[0] + "."
		for i := range r.rows {
			if strings.HasPrefix(r.rows[i].Code, same) {
				lastSame = i
			}
			if rowCreates(r.rows[i], "") != "-" {
				last = i
			}
		}
		if lastSame >= 0 {
			last = lastSame
		}
		r.rows = append(r.rows[:last+1], append([]api.ImportRow{row}, r.rows[last+1:]...)...)
	}
}

// rewriteRow gives row a code and label of kx's own, keeping its place in
// the file and adding params to a copy of its own.
func (r *importRun) rewriteRow(row *api.ImportRow, code, label string, params map[string]any) {
	m := map[string]any{}
	for k, v := range row.Params {
		if k != "input" {
			m[k] = v
		}
	}
	for k, v := range params {
		m[k] = v
	}
	row.Code, row.Label, row.Tone, row.Params = code, label, "", m
}

func (r *importRun) decodeProposal() error {
	r.proposal = map[string]any{}
	if len(r.chosen.Proposal) > 0 {
		d := json.NewDecoder(bytes.NewReader(r.chosen.Proposal))
		d.UseNumber()
		if err := d.Decode(&r.proposal); err != nil || r.proposal == nil {
			return errors.New("kx couldn't read Kubernetix's proposal for the app")
		}
	}
	r.env = map[string]string{}
	if m, ok := r.proposal["env_vars"].(map[string]any); ok {
		for k, v := range m {
			s, _ := v.(string)
			r.env[k] = s
		}
	}
	return nil
}

// usedContainer is the container the preview took the app from, when the
// pod has several.
func (r *importRun) usedContainer() string {
	for _, row := range r.rows {
		if row.Code == "image.other_containers" {
			return rowParams(row.Params).s("used")
		}
	}
	return ""
}

// fillEnv fills in the environment values Kubernetix hides from tokens
// (env_vars_hidden) from kx's own reading of the file. A value kx can't
// find there becomes an input (env.unreadable), never a guess.
func (r *importRun) fillEnv() {
	if hidden, _ := r.proposal["env_vars_hidden"].(bool); !hidden || len(r.env) == 0 {
		return
	}
	var values map[string]string
	ok := false
	if r.parsed != nil {
		w := importfile.Workload{Kind: r.chosen.Kind, Name: r.chosen.Name, Line: r.chosen.Line, Container: r.usedContainer()}
		values, ok = r.parsed.EnvValues(w)
	}
	for _, name := range sortedKeys(r.env) {
		if v, found := values[name]; ok && found {
			r.env[name] = v
			continue
		}
		delete(r.env, name)
		r.rows = append(r.rows, api.ImportRow{Code: envUnreadable, Label: "needs_input", Field: "env", Line: r.chosen.Line,
			Params: map[string]any{"name": name, "input": "env." + name}})
	}
}

// checkSecrets reads each of the file's secret values Kubernetix read, and
// keeps it only when its keyed check matches Kubernetix's: then kx read
// what Kubernetix read. Any other value becomes an input (secret.unreadable).
func (r *importRun) checkSecrets() {
	for i := range r.chosen.Secrets {
		s := &r.chosen.Secrets[i]
		if s.State != "in_file" {
			continue
		}
		if r.parsed != nil {
			p := importfile.Pointer{Secret: s.Source.Secret, Namespace: s.Source.Namespace, Key: s.Source.Key, Field: s.Source.Field}
			if v, ok := r.parsed.Verified(p, r.key, s.Check); ok {
				r.secrets[s.SaveAs] = v
				continue
			}
		}
		s.State, s.Code = "needs_value", "secret.unreadable"
		for j := range r.rows {
			row := &r.rows[j]
			if strings.HasPrefix(row.Code, "secret.") && rowParams(row.Params).s("save_as") == s.SaveAs {
				params := map[string]any{}
				for k, v := range row.Params {
					params[k] = v
				}
				params["input"] = "secret." + s.SaveAs
				row.Code, row.Label, row.Params = "secret.unreadable", "needs_input", params
			}
		}
	}
}

// listNeeds lists the inputs the rows ask for (params.input), once each.
// A needs-input row without one (env.invalid, a mounted placeholder) is
// shown but doesn't stop the app.
func (r *importRun) listNeeds() {
	seen := map[string]bool{}
	r.needs = nil
	for _, row := range r.rows {
		key := rowParams(row.Params).s("input")
		if row.Label != "needs_input" || key == "" || seen[key] {
			continue
		}
		seen[key] = true
		n := &importNeed{key: key, code: row.Code, line: rowLine(row)}
		if n.isSecret() {
			for i := range r.chosen.Secrets {
				if s := &r.chosen.Secrets[i]; s.SaveAs == n.name() {
					n.secret = s
				}
			}
			if n.secret == nil {
				continue // a secret the preview doesn't list can't be saved
			}
		}
		r.needs = append(r.needs, n)
	}
}

// findSecret finds the secret --secret or --leave-empty names: by the
// name it is saved as, else by its variable.
func (r *importRun) findSecret(name string) *api.ImportSecret {
	name = strings.TrimPrefix(name, "secret.")
	for _, byVar := range []bool{false, true} {
		for i := range r.chosen.Secrets {
			s := &r.chosen.Secrets[i]
			if s.State == "not_created" {
				continue
			}
			if (!byVar && s.SaveAs == name) || (byVar && s.EnvVar == name) {
				return s
			}
		}
	}
	return nil
}

func (r *importRun) need(key string) *importNeed {
	for _, n := range r.needs {
		if n.key == key {
			return n
		}
	}
	return nil
}

// applyFlags matches --secret, --leave-empty and --set to the app.
func (r *importRun) applyFlags() error {
	appName := candidateName(r.chosen)
	for _, name := range sortedKeys(r.flagSecrets) {
		s := r.findSecret(name)
		if s == nil {
			return &kxerr.Usage{What: appName + " has no secret called " + name + " that kx can save.", Fix: "See its secrets: kx import " + r.fileWord() + " --dry-run"}
		}
		if n := r.need("secret." + s.SaveAs); n != nil {
			if n.cantSave() {
				// Every secret this token can't save, not only this one:
				// the others would stop the next run the same way.
				var all []*importNeed
				for _, m := range r.needs {
					if m.cantSave() {
						all = append(all, m)
					}
				}
				what, fix := r.cantSaveCopy(all)
				return &kxerr.Usage{Code: "import_input_needed", What: what, Fix: fix}
			}
			n.given, n.from = true, name
		}
		r.secrets[s.SaveAs] = r.flagSecrets[name]
	}
	for name := range r.leave {
		matched := false
		if s := r.findSecret(name); s != nil {
			delete(r.secrets, s.SaveAs)
			r.leftSecret(s.SaveAs)
			if n := r.need("secret." + s.SaveAs); n != nil {
				n.left = true
			}
			matched = true
		}
		for _, n := range r.needs {
			if !n.isSecret() && (n.key == name || (strings.HasPrefix(n.key, "env.") && n.name() == name)) {
				if n.key == "image" {
					return &kxerr.Usage{What: appName + " needs an image, so it can't be left empty.", Fix: "Give one: --set image=ghcr.io/acme/web:1.4.2"}
				}
				n.left, matched = true, true
			}
		}
		if !matched {
			return &kxerr.Usage{What: "--leave-empty " + name + ": nothing called " + name + " needs a value in " + appName + ".", Fix: "See what it needs: kx import " + r.fileWord() + " --dry-run"}
		}
	}
	for _, n := range r.needs {
		if _, ok := r.sets[n.key]; ok && !n.isSecret() {
			n.given = true
		}
	}
	return nil
}

// leftSecret records a secret left out (by the name it'd be saved as), so
// it's never saved, even with a value from the file.
func (r *importRun) leftSecret(saveAs string) {
	if r.leftSecrets == nil {
		r.leftSecrets = map[string]bool{}
	}
	r.leftSecrets[saveAs] = true
}

func (r *importRun) secretLeft(saveAs string) bool { return r.leftSecrets[saveAs] }

// plainWordRe is a path a shell takes as it is.
var plainWordRe = regexp.MustCompile(`^[A-Za-z0-9._/][A-Za-z0-9._/-]*$`)

// fileWord is the FILE to put in a suggested command.
func (r *importRun) fileWord() string {
	switch {
	case r.file == "-" || mayBeSecret(r.file):
		return "FILE"
	case plainWordRe.MatchString(r.file):
		return r.file
	}
	return api.ShellQuote(r.file)
}

// ---------------------------------------------------------------------------
// Showing it
// ---------------------------------------------------------------------------

// appName is the new app's name: --set name, else the proposal's.
func (r *importRun) appName() string {
	if n, ok := r.sets["name"]; ok {
		return n
	}
	n, _ := r.proposal["name"].(string)
	return n
}

func (r *importRun) copyCtx() copyCtx {
	return copyCtx{kind: r.chosen.Kind, name: r.chosen.Name, plan: r.pv.Plan.Name, fullToken: r.fullToken()}
}

// fullToken reports a login that no other token would do better than: a
// token for the whole organization with Configure, or no token at all.
func (r *importRun) fullToken() bool {
	t := r.who.Token
	return t == nil || (!t.AppScoped() && t.Can(api.PermConfigure))
}

// show prints the table (or nothing yet, with --json) and the offer.
func (r *importRun) show() {
	if !r.a.jsonOut {
		r.table(r.copyCtx(), r.appName())
	}
	r.offer(r.rows)
}

func (r *importRun) table(c copyCtx, appName string) {
	rows := make([][]string, 0, len(r.rows))
	for _, row := range r.rows {
		line := "-"
		if l := rowLine(row); l > 0 {
			line = strconv.Itoa(l)
		}
		creates := rowCreates(row, appName)
		if size, ok := strings.CutPrefix(creates, "size "); ok {
			creates = "size " + titled(size)
		}
		rows = append(rows, []string{rowLabel(row), line, creates, rowWhy(row, c)})
	}
	r.p.Table([]string{"LABEL", "LINE", "WHAT WE CREATE", "WHY"}, rows)
}

// offer prints, on standard error, what the importer didn't bring in and
// what Business and Enterprise include, whenever the file has a trigger.
func (r *importRun) offer(rows []api.ImportRow) {
	lines := offerLines(r.pv.Triggers, rows, r.pv.Plan.Name, r.bookCall(), r.plansURL())
	for _, l := range lines {
		r.p.Info("%s", l)
	}
}

// bookCall is the booking link from the server, when it is a web address.
func (r *importRun) bookCall() string {
	u, err := url.Parse(r.cfg.BookCallURL)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return ""
	}
	return r.cfg.BookCallURL
}

func (r *importRun) plansURL() string { return r.s.DashboardURL("/plans?plan=business") }

// ---------------------------------------------------------------------------
// After the table
// ---------------------------------------------------------------------------

func (r *importRun) finish(ctx context.Context) error {
	switch {
	case r.o.dryRun:
		return r.printJSON()
	case !r.interactive && !r.o.yes:
		if err := r.missing(); err != nil {
			return err
		}
		if t := r.who.Token; t != nil && t.AppScoped() {
			return r.appTokenNote()
		}
		if err := r.printJSON(); err != nil {
			return err
		}
		r.p.Info("Nothing was created. To create and deploy it, run again with --yes.")
		return nil
	case r.interactive:
		if t := r.who.Token; t != nil && t.AppScoped() {
			return r.appTokenNote()
		}
		if err := r.canCreate(); err != nil {
			return err
		}
		ok, err := r.ask(ctx)
		if err != nil {
			return err
		}
		if !ok {
			if err := r.printJSON(); err != nil {
				return err
			}
			r.p.Info("Nothing was created.")
			return nil
		}
	}
	if err := r.missing(); err != nil {
		return err
	}
	if err := r.create(ctx); err != nil {
		return err
	}
	return r.printJSON()
}

// appTokenNote ends a run with an app's token, which can preview but never
// create: it says so instead of asking.
func (r *importRun) appTokenNote() error {
	if err := r.printJSON(); err != nil {
		return err
	}
	r.p.Info("Nothing was created: this token can only deploy %s, so it can't create apps.", or(r.who.Token.AppName, "one app"))
	r.p.Info("To create it, use a token for the whole organization with Deploy.")
	return nil
}

// missing stops with import_input_needed when an input has no value and
// isn't left out. Keys are listed, never values.
func (r *importRun) missing() error {
	var open []*importNeed
	for _, n := range r.needs {
		if n.open() {
			open = append(open, n)
		}
	}
	if len(open) == 0 {
		return nil
	}
	allCantSave := true
	for _, n := range open {
		allCantSave = allCantSave && n.cantSave()
	}
	if allCantSave {
		what, fix := r.cantSaveCopy(open)
		return &kxerr.Usage{Code: "import_input_needed", What: what, Fix: fix}
	}
	for _, n := range open {
		if n.cantSave() {
			what, _ := r.cantSaveCopy([]*importNeed{n})
			r.p.Info("%s %s can only be left empty (--leave-empty %s).", what, n.name(), n.name())
		}
	}
	keys := make([]string, len(open))
	for i, n := range open {
		keys[i] = n.key
	}
	noun := "a value"
	if len(open) > 1 {
		noun = fmt.Sprintf("%d values", len(open))
	}
	return &kxerr.Usage{
		Code: "import_input_needed",
		What: fmt.Sprintf("%s needs %s before kx can create it: %s.", r.appName(), noun, joinAnd(keys)),
		Fix:  "Give each with --secret NAME (the value of $NAME) or --set KEY=VALUE, or leave it out with --leave-empty NAME.",
	}
}

// cantSaveCopy is what kx says about secrets this token can't save
// (§3.6.6): the token can't save any, or only an admin can.
func (r *importRun) cantSaveCopy(ns []*importNeed) (what, fix string) {
	names := make([]string, len(ns))
	admin := false
	for i, n := range ns {
		names[i] = n.name()
		admin = admin || n.code == "secret.needs_admin"
	}
	list := joinAnd(names)
	// Every name, so the suggested command works as it is.
	leaveFlags := "--leave-empty " + strings.Join(names, " --leave-empty ")
	if admin {
		return "Only an admin can save secrets.", fmt.Sprintf("Ask an admin to add %s, or deploy without %s (%s).", list, itThem(len(ns)), leaveFlags)
	}
	browser, open := "", ""
	if r.cfg != nil && r.cfg.HandoffMinutes > 0 {
		browser = "kx import " + r.fileWord() + " --open"
		open = ", finish in the browser (" + browser + ")"
	}
	without := "deploy without " + itThem(len(ns)) + " (" + leaveFlags + ")"
	// A token for the whole organization with Configure is the most a token
	// can have: when Kubernetix still refuses, another token won't help. kx
	// can't tell why (token secrets switched off, or the token's creator
	// isn't an admin), so it says only what happened and what works.
	if r.fullToken() {
		if browser != "" {
			return "Kubernetix didn't let this token save secrets.", "Finish in the browser (" + browser + "), or " + without + " and add " + itThem(len(ns)) + " in the dashboard."
		}
		return "Kubernetix didn't let this token save secrets.", "Add " + list + " in the dashboard first, or " + without + " and add " + itThem(len(ns)) + " there after."
	}
	return "This token can't save secrets.", "Use a token for the whole organization with Configure" + open + ", or " + without + "."
}

// ask asks for each input the app still needs, then whether to create
// it. It returns false when the person says no.
func (r *importRun) ask(ctx context.Context) (bool, error) {
	var cantSave []*importNeed
	for _, n := range r.needs {
		if !n.open() {
			continue
		}
		if n.isSecret() && n.cantSave() {
			cantSave = append(cantSave, n)
			continue
		}
		if err := r.askOne(ctx, n); err != nil {
			return false, err
		}
	}
	if len(cantSave) > 0 {
		what, _ := r.cantSaveCopy(cantSave)
		r.p.Info("%s", what)
		names := make([]string, len(cantSave))
		for i, n := range cantSave {
			names[i] = n.name()
		}
		ok, err := r.p.Confirm(ctx, "Deploy "+r.appName()+" without "+joinAnd(names)+"?")
		if err != nil || !ok {
			return false, err
		}
		for _, n := range cantSave {
			n.left = true
			r.leftSecret(n.secret.SaveAs)
		}
	}
	var left []string
	for _, n := range r.needs {
		if n.left {
			left = append(left, n.name())
		}
	}
	if len(left) > 0 {
		r.p.Info("%s starts without %s; add %s later in the dashboard.", r.appName(), joinAnd(left), itThem(len(left)))
	}
	return r.p.Confirm(ctx, "Create "+r.appName()+" and deploy it?")
}

func itThem(n int) string {
	if n == 1 {
		return "it"
	}
	return "them"
}

// askOne asks for one input: a secret without echo, anything else as
// text. Enter alone leaves it out, except an image, which the app needs.
func (r *importRun) askOne(ctx context.Context, n *importNeed) error {
	if n.isSecret() {
		v, err := r.p.ReadSecret(ctx, "Value for "+n.name()+" (Enter to leave it out): ")
		if err != nil {
			return r.askFailed(ctx, err)
		}
		if v == "" {
			n.left = true
			r.leftSecret(n.secret.SaveAs)
			return nil
		}
		r.secrets[n.secret.SaveAs], n.given = v, true
		return nil
	}
	question := "Value for " + n.name() + " (Enter to leave it out):"
	switch n.key {
	case "image":
		question = "Image for " + r.appName() + ", like ghcr.io/acme/web:1.4.2:"
	case "command":
		question = "The command for " + r.appName() + ", words separated by spaces (Enter to use the image's own):"
	case "args":
		question = "The arguments for " + r.appName() + ", separated by spaces (Enter to use the image's own):"
	}
	for tries := 0; ; tries++ {
		v, err := r.p.Ask(ctx, question, "")
		if err != nil {
			return r.askFailed(ctx, err)
		}
		if v == "" && n.key != "image" {
			n.left = true
			return nil
		}
		err = checkImportSet(n.key, v)
		if err == nil {
			r.sets[n.key], n.given = v, true
			return nil
		}
		if tries == 2 {
			return err
		}
		r.p.Warn("That can't be used as %s; try again.", n.name())
	}
}

// askFailed turns a prompt that ended without an answer into the list of
// what's missing.
func (r *importRun) askFailed(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if errors.Is(err, ui.ErrNoChoice) || errors.Is(err, io.EOF) {
		if m := r.missing(); m != nil {
			return m
		}
	}
	return err
}

// ---------------------------------------------------------------------------
// Creating it
// ---------------------------------------------------------------------------

type importBinding struct {
	SecretName string `json:"secret_name"`
	Type       string `json:"type"`
	EnvVar     string `json:"env_var"`
}

// toCreate is the secrets kx saves, in the preview's order.
func (r *importRun) toCreate() []*api.ImportSecret {
	var out []*api.ImportSecret
	for i := range r.chosen.Secrets {
		s := &r.chosen.Secrets[i]
		if _, ok := r.secrets[s.SaveAs]; ok && s.State != "not_created" && !r.secretLeft(s.SaveAs) {
			out = append(out, s)
		}
	}
	return out
}

// appBody is the POST /apps request: the proposal as Kubernetix sent it,
// with the import's ID, the filled-in environment, the person's changes,
// and bindings to the secrets kx saved.
func (r *importRun) appBody(saved []*api.ImportSecret) (json.RawMessage, error) {
	m := map[string]any{}
	for k, v := range r.proposal {
		m[k] = v
	}
	delete(m, "env_vars_hidden")
	m["import_id"] = r.importID
	env := map[string]string{}
	for k, v := range r.env {
		env[k] = v
	}
	for k, v := range r.sets {
		switch k {
		case "name", "size":
			m[k] = v
		case "image":
			m["image_url"] = v
		case "port", "replicas":
			n, _ := strconv.Atoi(v)
			m[k] = n
		case "command", "args":
			m[k] = strings.Fields(v)
		default:
			env[strings.TrimPrefix(k, "env.")] = v
		}
	}
	for _, n := range r.needs {
		if n.left && (n.key == "command" || n.key == "args") {
			delete(m, n.key)
		}
	}
	if len(env) > 0 {
		m["env_vars"] = env
	} else {
		delete(m, "env_vars")
	}
	if len(saved) > 0 {
		bindings := make([]importBinding, len(saved))
		for i, s := range saved {
			bindings[i] = importBinding{SecretName: s.SaveAs, Type: "env", EnvVar: s.EnvVar}
		}
		m["secret_bindings"] = bindings
	}
	return json.Marshal(m)
}

// create saves the file's secrets, then creates the app bound to them, then
// deploys it, the dashboard's order and rules (§5.4): the first failure
// stops everything, and says which secrets were already saved.
func (r *importRun) create(ctx context.Context) error {
	name := r.appName()
	image, _ := r.proposal["image_url"].(string)
	if v, ok := r.sets["image"]; ok {
		image = v
	}
	if !config.ValidAppName(name) {
		return &kxerr.Usage{Code: "import_input_needed", What: "The app's name in the file isn't one Kubernetix takes.", Fix: "Choose one with --set name=NAME."}
	}
	if image == "" {
		return &kxerr.Usage{Code: "import_input_needed", What: name + " needs an image before kx can create it.", Fix: "Give one: --set image=ghcr.io/acme/web:1.4.2"}
	}
	toCreate := r.toCreate()
	values := map[string]string{}
	for _, s := range toCreate {
		values[s.SaveAs] = r.secrets[s.SaveAs]
	}
	// A failed deploy prints the app's log lines, which could print a
	// value: GitHub hides each from the job's log from here on.
	maskValues(r.a, values)

	key, err := uuid.V4()
	if err != nil {
		return err
	}
	opts := deploy.Options{
		NewApp: name, Org: r.org, Image: image,
		IdempotencyKey: key, NoWait: r.o.noWait, Timeout: r.timeout,
		Now: r.a.Now, Sleep: r.a.Sleep,
		StopCommands: r.s.CI.Provider == ci.GitHub,
		Create: func(ctx context.Context) (*api.App, error) {
			return r.createApp(ctx, name, toCreate)
		},
	}
	res, err := deploy.Run(ctx, r.c, opts, *r.p)
	if err != nil {
		return err
	}
	r.created = &importCreatedJSON{App: res.App, AppID: res.AppID, URL: res.URL, Version: res.Version}
	if !r.a.jsonOut {
		switch {
		case res.URL != "":
			r.p.Result(res.URL)
		case res.Status == "started":
			r.p.Info("Check on it: kx status --app %s", res.App)
		default:
			r.p.Warn("%s is live, but Kubernetix hasn't given it a URL yet.", res.App)
			r.p.Info("Check on it: kx status --app %s", res.App)
		}
	}
	return nil
}

// createApp saves each secret, then creates the app.
func (r *importRun) createApp(ctx context.Context, name string, toCreate []*api.ImportSecret) (*api.App, error) {
	var saved []*api.ImportSecret
	kept := func() {
		if len(saved) == 0 {
			return
		}
		names := make([]string, len(saved))
		for i, s := range saved {
			names[i] = s.SaveAs
		}
		stay := "they stay"
		if len(names) == 1 {
			stay = "it stays"
		}
		r.p.Info("kx saved %s before this, and %s in %s.", joinAnd(names), stay, r.org)
	}
	for _, s := range toCreate {
		err := r.c.CreateSecret(ctx, r.org, api.CreateSecretRequest{Name: s.SaveAs, Value: r.secrets[s.SaveAs], ImportID: r.importID})
		if err != nil {
			r.p.StepFailed("Failed", "secret "+s.SaveAs+"; nothing else was created", 0)
			kept()
			return nil, err
		}
		saved = append(saved, s)
		r.p.Step("Saved", "secret "+s.SaveAs, 0)
	}
	body, err := r.appBody(saved)
	if err != nil {
		return nil, err
	}
	r.c.Ctx.App = name
	app, err := r.c.CreateAppFrom(ctx, body)
	if err != nil {
		kept()
		var apiErr *api.Error
		if errors.As(err, &apiErr) && apiErr.Code == "duplicate_app" {
			return nil, &kxerr.Usage{Code: "duplicate_app", What: "An app called " + name + " already exists in " + r.org + ".",
				Fix: "Run kx import again, and Kubernetix proposes another name; or choose one with --set name=NAME."}
		}
		return nil, err
	}
	return app, nil
}

// ---------------------------------------------------------------------------
// --open
// ---------------------------------------------------------------------------

// handoffIDRe is what a hand-off's ID looks like (128 random bits, base64url).
var handoffIDRe = regexp.MustCompile(`^[A-Za-z0-9_-]{16,64}$`)

// handOff asks Kubernetix to keep its reading of the chosen app for the
// dashboard, and opens Review there. Nothing is created here.
func (r *importRun) handOff(ctx context.Context) error {
	pv := r.pv
	if r.o.app == "" {
		var err error
		if pv, err = r.send(ctx, &api.ImportHandoff{Candidate: r.chosen.Name}); err != nil {
			return err
		}
	}
	if !handoffIDRe.MatchString(pv.HandoffID) {
		return &kxerr.ImportNotAvailable{Org: r.org, Open: true, Uploaded: true}
	}
	page := r.s.DashboardURL("/apps/new?source=yaml&handoff=" + url.QueryEscape(pv.HandoffID))
	if r.a.jsonOut {
		if err := r.prepare(); err != nil {
			return err
		}
		if err := r.printJSON(); err != nil {
			return err
		}
	}
	if r.a.CanOpenBrowser() && r.a.OpenBrowser(page) == nil {
		r.p.Info("Opening %s so you can finish importing %s on Review.", r.s.DashboardHost(), candidateName(r.chosen))
		r.p.Info("If your browser didn't open, go to %s", page)
	} else {
		r.p.Info("Open this page to finish importing %s on Review:", candidateName(r.chosen))
		r.p.Info("%s", page)
	}
	r.p.Info("The link works once, for you, for %d minutes.", r.cfg.HandoffMinutes)
	return nil
}

// ---------------------------------------------------------------------------
// --json
// ---------------------------------------------------------------------------

type importJSON struct {
	ImportID     string             `json:"import_id"`
	File         importFileJSON     `json:"file"`
	Apps         []importAppJSON    `json:"apps"`
	Rows         []importRowJSON    `json:"rows"`
	InputsNeeded []importInputJSON  `json:"inputs_needed"`
	Offer        importOfferJSON    `json:"offer"`
	Created      *importCreatedJSON `json:"created"`
	DryRun       bool               `json:"dry_run"`
}

type importFileJSON struct {
	Bytes     int `json:"bytes"`
	Documents int `json:"documents"`
}

type importAppJSON struct {
	Name       string `json:"name"`
	Kind       string `json:"kind"`
	Line       int    `json:"line"`
	Importable bool   `json:"importable"`
	Chosen     bool   `json:"chosen"`
}

type importRowJSON struct {
	Label   string `json:"label"`
	Code    string `json:"code"`
	Field   string `json:"field"`
	Line    int    `json:"line"`
	Creates string `json:"creates"`
	Reason  string `json:"reason"`
}

type importInputJSON struct {
	Key  string `json:"key"`
	Kind string `json:"kind"` // secret or value
	Line int    `json:"line"`
	Code string `json:"code"`
}

type importOfferJSON struct {
	Shown       bool     `json:"shown"`
	Triggers    []string `json:"triggers"`
	BookCallURL string   `json:"book_call_url"`
	PlansURL    string   `json:"plans_url"`
}

type importCreatedJSON struct {
	App     string `json:"app"`
	AppID   string `json:"app_id"`
	URL     string `json:"url"`
	Version int    `json:"version"`
}

// printJSON prints the run as one JSON object, with --json.
func (r *importRun) printJSON() error {
	if !r.a.jsonOut {
		return nil
	}
	out := importJSON{
		ImportID: r.importID,
		File:     importFileJSON{Bytes: r.size, Documents: r.pv.Summary.Documents},
		Apps:     []importAppJSON{}, Rows: []importRowJSON{}, InputsNeeded: []importInputJSON{},
		Offer:   importOfferJSON{Shown: len(r.pv.Triggers) > 0, Triggers: append([]string{}, r.pv.Triggers...), BookCallURL: r.bookCall(), PlansURL: r.plansURL()},
		Created: r.created,
		DryRun:  r.o.dryRun,
	}
	for i := range r.pv.Candidates {
		c := &r.pv.Candidates[i]
		out.Apps = append(out.Apps, importAppJSON{Name: c.Name, Kind: c.Kind, Line: c.Line, Importable: c.Importable, Chosen: c == r.chosen})
	}
	c, name := r.copyCtx(), r.appName()
	for _, row := range r.rows {
		out.Rows = append(out.Rows, importRowJSON{Label: row.Label, Code: safeCode(row.Code), Field: row.Field, Line: rowLine(row), Creates: rowCreates(row, name), Reason: rowWhy(row, c)})
	}
	for _, n := range r.needs {
		if n.open() {
			kind := "value"
			if n.isSecret() {
				kind = "secret"
			}
			out.InputsNeeded = append(out.InputsNeeded, importInputJSON{Key: n.key, Kind: kind, Line: n.line, Code: safeCode(n.code)})
		}
	}
	return r.p.PrintJSON(out)
}
