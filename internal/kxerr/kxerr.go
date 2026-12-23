// Package kxerr holds the errors kx raises itself, before or instead of an
// API call. Each one names a situation the error table in the README
// describes; api.Explain turns them (and API errors) into the two lines kx
// prints and the exit code it returns.
//
// The Error strings are for logs and tests only. They never contain a token.
package kxerr

import (
	"errors"
	"fmt"
	"time"
)

// TokenSource says where the token in use came from, which changes the fix
// kx suggests when the token stops working.
type TokenSource string

const (
	// SourceNone means no token was found.
	SourceNone TokenSource = ""
	// SourceLogin is a token saved on this computer by kx login.
	SourceLogin TokenSource = "login"
	// SourceEnv is the KX_TOKEN environment variable (usually a CI secret).
	SourceEnv TokenSource = "env"
	// SourcePaste is a token being entered during kx login.
	SourcePaste TokenSource = "paste"
)

// ErrNotLoggedIn means there is no token for kx to use.
var ErrNotLoggedIn = errors.New("not logged in")

// ErrNoPushPermission means the token cannot mint registry credentials.
var ErrNoPushPermission = errors.New("token cannot push images")

// ErrDockerMissing means the docker command is not installed.
var ErrDockerMissing = errors.New("docker is not installed")

// ErrDockerStopped means docker is installed but its engine is not running.
var ErrDockerStopped = errors.New("docker is not running")

// ErrDockerWindowsContainers means Docker Desktop is in Windows-containers mode.
var ErrDockerWindowsContainers = errors.New("docker is in windows containers mode")

// ErrNotLinked means no app was given and the folder has no .kx.json.
var ErrNotLinked = errors.New("folder is not linked to an app")

// Unlinked means the folder isn't linked to an app and Command (status,
// logs, open) can't use the organization's only app: Org has none, or
// has several, named in Apps.
type Unlinked struct {
	Org, Command string
	Apps         []string
}

func (e *Unlinked) Error() string { return "folder is not linked to an app" }

// ErrLoginInCI means kx login was run inside a CI job.
var ErrLoginInCI = errors.New("kx login does not run in CI")

// LoginEnded means the token saved for Org has expired.
type LoginEnded struct{ Org string }

func (e *LoginEnded) Error() string { return "login to " + e.Org + " has ended" }

// OrgNotLoggedIn means the folder (FromFolder) or --org/KX_ORG names Org,
// but this computer only holds tokens for LoggedIn.
type OrgNotLoggedIn struct {
	Org        string
	LoggedIn   []string
	FromFolder bool
}

func (e *OrgNotLoggedIn) Error() string { return "not logged in to " + e.Org }

// LoggedInElsewhere means a command logged in by itself for Org, but the
// token pasted was for TokenOrg (and was saved for it). LastLogin means
// Org came only from this computer's last login, not from the folder, a
// flag or KX_ORG; Command is then the command to run again ("kx deploy").
type LoggedInElsewhere struct {
	Org, TokenOrg string
	LastLogin     bool
	Command       string
}

func (e *LoggedInElsewhere) Error() string {
	return "logged in to " + e.TokenOrg + ", not " + e.Org
}

// TokenOrgMismatch means KX_TOKEN belongs to TokenOrg, but --org, KX_ORG
// or the folder's .kx.json (FromFolder) names Org.
type TokenOrgMismatch struct {
	TokenOrg   string
	Org        string
	FromFolder bool
}

func (e *TokenOrgMismatch) Error() string {
	return "KX_TOKEN is for " + e.TokenOrg + ", not " + e.Org
}

// ErrTokenCreateMoved means kx token create was run: tokens can't create
// tokens, so only people signed in to the dashboard create them.
var ErrTokenCreateMoved = errors.New("tokens are created in the dashboard")

// TokenLacks means the token in use (from Source, for Org) doesn't have
// Permissions ("deploy", "read", "registry:push", "configure"), which
// Command ("kx env"; "" means kx deploy) needs.
type TokenLacks struct {
	Permissions []string
	Source      TokenSource
	Org         string
	Command     string
}

func (e *TokenLacks) Error() string {
	return fmt.Sprintf("token lacks the %v permissions", e.Permissions)
}

// State is what kx knows of a fact: Yes, No or Unknown. The zero value
// means the fact doesn't apply.
type State int

// The States.
const (
	NotApplicable State = iota
	Yes
	No
	Unknown
)

// Change is an error from a command that changes an app's configuration
// (kx env set and unset, kx scale), with what became of the change. Saved
// is whether the change is on the app as kx stops; Restored, after a
// failed deploy, whether Kubernetix put the app back, undoing it (to
// RestoredTo, when that is a version). SavedUnknown and RestoredUnknown say
// why kx doesn't know, when it doesn't. DeploymentID and Version are the
// deploy kx started, if any. Note is the line that says what became of the
// change, empty when nothing was saved.
type Change struct {
	Err             error
	Saved           State
	SavedUnknown    string
	Restored        State
	RestoredUnknown string
	RestoredTo      int
	DeploymentID    string
	Version         int
	Note            string
	// Fix, when set, replaces the fix line of Err's explanation.
	Fix string
}

func (e *Change) Error() string { return e.Err.Error() }
func (e *Change) Unwrap() error { return e.Err }

// TokenAppMismatch means an app-scoped token for TokenApp was asked to act on App.
type TokenAppMismatch struct{ TokenApp, App string }

func (e *TokenAppMismatch) Error() string {
	return "token is for app " + e.TokenApp + ", not " + e.App
}

// InvalidToken means a token failed the local format or checksum check, or
// is a legacy ct_ key.
type InvalidToken struct {
	Source TokenSource
	Legacy bool
	Reason string
}

func (e *InvalidToken) Error() string {
	if e.Legacy {
		return "legacy ct_ keys are not supported"
	}
	return "invalid token: " + e.Reason
}

// Why an API URL was refused (InsecureURL.Reason).
const (
	URLNotHTTPS        = "not_https"   // not https, and not http to a loopback address
	URLCredentials     = "credentials" // has a user name or password
	URLQueryOrFragment = "query"       // has a ?query or #fragment
	URLInvalid         = "invalid"     // not a URL with a host
)

// InsecureURL means kx refused an API URL: it is not https (and not http
// to a loopback address), or it carries credentials, a query or a fragment,
// or it is not a URL at all.
type InsecureURL struct {
	URL    string
	Source string // "KX_API_URL", "--api-url", "config", or "" when unknown
	Reason string // one of the URL* constants; "" means URLNotHTTPS
}

func (e *InsecureURL) Error() string {
	return "refusing API URL from " + e.Source + " (" + e.Reason + ")"
}

// ImportNotAvailable means kx import can't run against this Kubernetix:
// importing is off for Org (or the server has no importer yet); with
// TooOld, this kx is older than MinVersion, the oldest kx the importer
// takes; with Open, the importer can't hand a file over to the dashboard
// yet (kx import --open). Nothing was uploaded, unless Uploaded: then
// Kubernetix read the file but kept nothing for the dashboard.
type ImportNotAvailable struct {
	Org        string
	TooOld     bool
	MinVersion string
	Open       bool
	Uploaded   bool
}

func (e *ImportNotAvailable) Error() string { return "importing is not available" }

// AppTokenCreate means an app's token was asked to create an app (kx
// import --yes): only a token for the whole organization can. TokenApp is
// the token's app.
type AppTokenCreate struct {
	TokenApp string
	Source   TokenSource
	Org      string
}

func (e *AppTokenCreate) Error() string { return "an app's token can't create apps" }

// Usage is a mistake in how kx was called. What and Fix are shown as-is.
type Usage struct {
	What, Fix string
	// Code, when set, is the problem code instead of "usage".
	Code string
}

func (e *Usage) Error() string { return e.What }

// NoDockerfile means Dir has no Dockerfile, and kx didn't write one. Why
// (one of the NoDockerfile* reasons) changes the fix. When kx recognised
// the app but can't write a Dockerfile for it, What and Fix say why.
// Exposed, for NoDockerfileEnvExposed, names the .env files (relative to
// Dir) that would go into the image; it is set when .dockerignore does
// list .env, so the general wording would contradict the file.
type NoDockerfile struct {
	Dir       string
	Why       string
	What, Fix string
	Exposed   []string
}

// Why kx didn't write a Dockerfile (NoDockerfile.Why).
const (
	// NoDockerfileManual: the person said no, or there was no terminal
	// to ask on.
	NoDockerfileManual = ""
	// NoDockerfileCI: kx runs in CI, where nobody can see what it writes.
	NoDockerfileCI = "ci"
	// NoDockerfileUndetected: kx couldn't tell what kind of app it is.
	NoDockerfileUndetected = "undetected"
	// NoDockerfileEnvExposed: a .env file would be copied into the image,
	// because the folder's .dockerignore doesn't list it, and the person
	// didn't want kx to add it.
	NoDockerfileEnvExposed = "env_exposed"
)

func (e *NoDockerfile) Error() string { return "no Dockerfile in " + e.Dir }

// DeployLimit means Org has used today's deploys. Plan is optional; Now
// defaults to the current time.
type DeployLimit struct {
	Org   string
	Plan  string // e.g. "free"
	Limit int
	Now   time.Time
}

func (e *DeployLimit) Error() string { return fmt.Sprintf("daily deploy limit of %d reached", e.Limit) }

// PushRateLimited means the token minted registry credentials too often.
type PushRateLimited struct{ Wait time.Duration }

func (e *PushRateLimited) Error() string { return "registry credential rate limit reached" }

// DeployFailed means version Version of App did not go live.
// ServingVersion is the version still serving, 0 if none. Reason is the
// platform's customer-facing message, if any, and Code its class for the
// failure (e.g. quota_blocked), if any. NotStarting is set when kx saw,
// while it waited, why the version's containers didn't get ready.
type DeployFailed struct {
	App            string
	Version        int
	ServingVersion int
	// RestoredAs is the version Kubernetix recorded when it put
	// ServingVersion back after this deploy failed (an automatic
	// rollback), 0 when it recorded none.
	RestoredAs  int
	Reason      string
	Code        string
	NotStarting *NotStarting
}

// NotStarting describes what kx saw of a version whose containers ran but
// didn't get ready for After: they crashed on start, or didn't answer the
// HTTP health check (HealthCheck) on Path at Port (each empty or 0 when
// not known). Rollback is set when the version is a rollback, which
// changes the advice.
type NotStarting struct {
	After       time.Duration
	HealthCheck bool
	Path        string
	Port        int
	Rollback    bool
}

func (e *DeployFailed) Error() string { return fmt.Sprintf("%s v%d failed", e.App, e.Version) }

// WaitTimeout means kx stopped waiting for App vVersion after After.
// NotStarting is set when kx saw why its containers weren't getting ready.
type WaitTimeout struct {
	App         string
	Version     int
	After       time.Duration
	NotStarting *NotStarting
}

func (e *WaitTimeout) Error() string { return fmt.Sprintf("%s v%d still starting", e.App, e.Version) }

// BuildFailed wraps a failed docker build.
type BuildFailed struct{ Err error }

func (e *BuildFailed) Error() string { return "build failed: " + errString(e.Err) }
func (e *BuildFailed) Unwrap() error { return e.Err }

// PushFailed wraps a failed docker push.
type PushFailed struct{ Err error }

func (e *PushFailed) Error() string { return "push failed: " + errString(e.Err) }
func (e *PushFailed) Unwrap() error { return e.Err }

// MultiRegion means App runs in several regions, which kx does not deploy.
type MultiRegion struct{ App string }

func (e *MultiRegion) Error() string { return e.App + " is a multi-region app" }

func errString(err error) string {
	if err == nil {
		return "unknown error"
	}
	return err.Error()
}

// BadConfig means a settings file could not be read. Project is true for a
// folder's .kx.json and false for kx's own settings file.
type BadConfig struct {
	Path    string
	Project bool
	Reason  string
}

func (e *BadConfig) Error() string { return "cannot read " + e.Path + ": " + e.Reason }

// NotLive means App has no live URL yet.
type NotLive struct{ App string }

func (e *NotLive) Error() string { return e.App + " is not live" }

// NoVersion means App has no deployment called Version (e.g. "v99").
type NoVersion struct{ App, Version string }

func (e *NoVersion) Error() string { return e.App + " has no " + e.Version }

// NoToken means no token in Org matches Which (a prefix, ID or name).
type NoToken struct{ Which, Org string }

func (e *NoToken) Error() string { return "no token " + e.Which }

// ErrDockerPermission means Docker is running but this user may not use it
// (on Linux, usually not being in the docker group).
var ErrDockerPermission = errors.New("not allowed to use docker")

// PreviousRunning means App's newest deployment, vVersion, was still in
// progress after After, so kx did not start another one.
type PreviousRunning struct {
	App     string
	Version int
	After   time.Duration
}

func (e *PreviousRunning) Error() string {
	return fmt.Sprintf("%s v%d is still deploying", e.App, e.Version)
}

// StoppedWaiting means kx was interrupted while waiting for App vVersion,
// which keeps deploying.
type StoppedWaiting struct {
	App     string
	Version int
}

func (e *StoppedWaiting) Error() string {
	return fmt.Sprintf("stopped waiting for %s v%d", e.App, e.Version)
}

// NothingLive means App has no live version, so there is nothing to roll
// back from.
type NothingLive struct{ App string }

func (e *NothingLive) Error() string { return e.App + " has nothing live" }

// NoRollbackTarget means App has no earlier live version with a different
// image.
type NoRollbackTarget struct{ App string }

func (e *NoRollbackTarget) Error() string { return e.App + " has nothing to roll back to" }

// AlreadyLive means the version asked for is the one serving.
type AlreadyLive struct {
	App     string
	Version int
}

func (e *AlreadyLive) Error() string { return fmt.Sprintf("%s v%d is already live", e.App, e.Version) }

// NotRollbackable means App vVersion never went live, so it can't be
// rolled back to.
type NotRollbackable struct {
	App     string
	Version int
}

func (e *NotRollbackable) Error() string {
	return fmt.Sprintf("%s v%d never went live", e.App, e.Version)
}

// ErrTagExists means the registry already has the image tag kx pushed and
// won't replace it (immutable tags).
var ErrTagExists = errors.New("the registry already has that image tag")

// TagTaken means the registry already has the tag Tag in the repository
// Image (registry.kubernetix.ai/acme-corp/shop-api) for another commit's
// image (or one that doesn't say), and kx never moves it. Digest is what
// the tag holds, when kx knows. FromFlag says the tag came from --tag, not
// from the commit's version tag. Raced says another image took the tag
// while kx was placing it.
type TagTaken struct {
	Image, Tag, Digest string
	FromFlag, Raced    bool
}

func (e *TagTaken) Error() string { return e.Image + ":" + e.Tag + " already holds another image" }

// TagCheckFailed means kx couldn't find out whether the registry already
// has the tag Tag in the repository Image, so it didn't push it. Cause is
// one of the Check* values below; Err is the error itself, for logs.
type TagCheckFailed struct {
	Image, Tag, Cause string
	Err               error
}

// Why a tag lookup failed.
const (
	CheckNetwork     = ""            // no answer, or one kx couldn't use
	CheckRefused     = "refused"     // the registry refused the credential
	CheckUnavailable = "unavailable" // the registry answered with a server error
)

func (e *TagCheckFailed) Error() string {
	return "checking " + e.Image + ":" + e.Tag + ": " + errString(e.Err)
}

// ErrNoDigest means Docker pushed an image without reporting its digest,
// so kx can't pin the deploy to the image it uploaded.
var ErrNoDigest = errors.New("docker did not report the pushed image's digest")

// RollbackUnconfirmed means the rollback request of App to vVersion got no
// clear answer (a gateway error, a timeout or a broken connection), so it
// may or may not have started. kx never resends it.
type RollbackUnconfirmed struct {
	App     string
	Version int
}

func (e *RollbackUnconfirmed) Error() string {
	return fmt.Sprintf("rollback of %s to v%d unconfirmed", e.App, e.Version)
}

// DockerContextUnknown means the active Docker context (Name) isn't the
// default one and kx couldn't read a usable address for it, so it can't
// reach the engine that built the image.
type DockerContextUnknown struct{ Name string }

func (e *DockerContextUnknown) Error() string { return "cannot read docker context " + e.Name }
