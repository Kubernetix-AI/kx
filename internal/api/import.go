package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
)

// The YAML importer's routes (kx import). A preview creates nothing but
// the import's record; an app is created by POST /apps, as everywhere.

// ImportConfig is GET /apps/import/config: whether the importer is on for
// the token's organization and, when it is, its limits and links.
type ImportConfig struct {
	Enabled       bool   `json:"enabled"`
	MaxBytes      int    `json:"max_bytes"`
	MaxDocuments  int    `json:"max_documents"`
	RetentionDays int    `json:"retention_days"`
	BookCallURL   string `json:"book_call_url"`
	CLIMinVersion string `json:"cli_min_version"`
	// HandoffMinutes is how long a hand-off to the dashboard (kx import
	// --open) is kept; 0 means this Kubernetix can't hand off yet.
	HandoffMinutes int `json:"handoff_minutes,omitempty"`
}

// ImportPreviewRequest is the body of POST /apps/import/preview. Text is
// the file; CheckKey keys the checks of its Secret values, and is never
// sent anywhere else. Handoff asks Kubernetix to keep its reading of one
// candidate for the dashboard (--open).
type ImportPreviewRequest struct {
	ImportID string         `json:"import_id"`
	Text     string         `json:"text"`
	Entry    string         `json:"entry"` // "cli"
	Input    string         `json:"input"` // "file" or "stdin"
	CheckKey string         `json:"check_key"`
	Handoff  *ImportHandoff `json:"handoff,omitempty"`
}

// ImportHandoff names the candidate the dashboard opens.
type ImportHandoff struct {
	Candidate string `json:"candidate"`
}

// ImportPreview is the preview's answer: what Kubernetix would create
// from the file. It never holds a Secret value, and an API token's answer
// holds no environment value either (EnvVarsHidden in the proposal).
type ImportPreview struct {
	// Result is "ok", or a read.* code when the file couldn't be read
	// (Error says where).
	Result     string            `json:"result"`
	Error      *ImportReadError  `json:"error,omitempty"`
	Summary    ImportSummary     `json:"summary"`
	Plan       ImportPlan        `json:"plan"`
	Candidates []ImportCandidate `json:"candidates"`
	Triggers   []string          `json:"triggers"`
	Compose    *ImportCompose    `json:"compose"`
	HandoffID  string            `json:"handoff_id,omitempty"`
}

// ImportReadError says why a file couldn't be read.
type ImportReadError struct {
	Code   string         `json:"code"`
	Line   int            `json:"line,omitempty"`
	Params map[string]any `json:"params,omitempty"`
}

// ImportSummary counts what the file holds.
type ImportSummary struct {
	Documents int      `json:"documents"`
	Objects   int      `json:"objects"`
	Kinds     []string `json:"kinds"`
}

// ImportPlan is the organization's plan, as the preview fitted the app
// to it.
type ImportPlan struct {
	Name         string   `json:"name"`
	AppsUsed     int64    `json:"apps_used"`
	AppsLimit    int64    `json:"apps_limit"`
	SecretsUsed  int64    `json:"secrets_used"`
	SecretsLimit int64    `json:"secrets_limit"`
	AllowedSizes []string `json:"allowed_sizes"`
	MaxReplicas  int      `json:"max_replicas"`
}

// ImportCandidate is one workload of the file. Proposal, for one Kubernetix
// can import, is the body of POST /apps that would create it: kx sends it
// back as it came, with what the person changed and filled in.
type ImportCandidate struct {
	Index      int             `json:"index"`
	Kind       string          `json:"kind"`
	Name       string          `json:"name"`
	Line       int             `json:"line"`
	Importable bool            `json:"importable"`
	Default    bool            `json:"default"`
	Reason     string          `json:"reason,omitempty"`
	Proposal   json.RawMessage `json:"proposal,omitempty"`
	Secrets    []ImportSecret  `json:"secrets"`
	Rows       []ImportRow     `json:"rows"`
	OtherRows  []ImportRow     `json:"other_rows"`
}

// ImportSecret is one environment variable the app takes from a Secret:
// where the value is in the file (Source), the name Kubernetix would save
// it as, and, for a value in the file, the keyed check of what the server
// read. State is in_file, needs_value or not_created.
type ImportSecret struct {
	ID     string             `json:"id"`
	EnvVar string             `json:"env_var"`
	SaveAs string             `json:"save_as,omitempty"`
	Source ImportSecretSource `json:"source"`
	State  string             `json:"state"`
	Code   string             `json:"code"`
	Check  string             `json:"check,omitempty"`
	Line   int                `json:"line,omitempty"`
}

// ImportSecretSource points at a Secret value in the file.
type ImportSecretSource struct {
	Secret    string `json:"secret"`
	Namespace string `json:"namespace"`
	Key       string `json:"key"`
	Field     string `json:"field"`
}

// ImportRow is one line of the preview: what became of part of the file.
// Params hold names, numbers and paths, never a value from the file; a
// row that needs input names it in Params["input"].
type ImportRow struct {
	Code   string         `json:"code"`
	Label  string         `json:"label"`
	Tone   string         `json:"tone,omitempty"`
	Field  string         `json:"field"`
	Line   int            `json:"line,omitempty"`
	Column int            `json:"column,omitempty"`
	Lines  []int          `json:"lines,omitempty"`
	Params map[string]any `json:"params,omitempty"`
}

// ImportCompose lists a Docker Compose file's services.
type ImportCompose struct {
	Services []ImportComposeService `json:"services"`
}

// ImportComposeService is one Compose service.
type ImportComposeService struct {
	Name      string `json:"name"`
	Image     string `json:"image,omitempty"`
	Port      int    `json:"port,omitempty"`
	HasBuild  bool   `json:"has_build"`
	ManagedDB bool   `json:"managed_db"`
	Line      int    `json:"line"`
}

// CreateSecretRequest is the body of POST /orgs/{org}/secrets. A token
// may save a secret only for a kx import (ImportID).
type CreateSecretRequest struct {
	Name     string `json:"name"`
	Value    string `json:"value"`
	ImportID string `json:"import_id,omitempty"`
}

// ImportConfig asks whether the importer is on for the token's
// organization, and its limits.
func (c *Client) ImportConfig(ctx context.Context) (*ImportConfig, error) {
	var out ImportConfig
	return &out, c.do(ctx, http.MethodGet, "/apps/import/config", nil, nil, "", &out)
}

// PreviewImport sends a file to be translated. Kubernetix stores the
// preview under the request's import ID (a second preview replaces the
// first), so it is sent with an idempotency key, which makes the client
// retry it when the importer is busy.
func (c *Client) PreviewImport(ctx context.Context, req ImportPreviewRequest, idempotencyKey string) (*ImportPreview, error) {
	var out ImportPreview
	return &out, c.do(ctx, http.MethodPost, "/apps/import/preview", nil, req, idempotencyKey, &out)
}

// CreateSecret saves a secret in org. It is not retried after an answer
// that may have saved it (a second try would be refused as a duplicate),
// only after "too many requests", which saved nothing.
func (c *Client) CreateSecret(ctx context.Context, org string, req CreateSecretRequest) error {
	return c.do(ctx, http.MethodPost, "/orgs/"+url.PathEscape(org)+"/secrets", nil, req, "", nil)
}

// CreateAppFrom creates an app from body, a whole POST /apps request (an
// import's proposal, with what the person changed).
func (c *Client) CreateAppFrom(ctx context.Context, body json.RawMessage) (*App, error) {
	var out App
	return &out, c.do(ctx, http.MethodPost, "/apps", nil, body, "", &out)
}
