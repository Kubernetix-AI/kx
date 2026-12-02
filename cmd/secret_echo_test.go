package cmd

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/kubernetix-ai/kx/internal/kxerr"
)

// echoCase is one command line for TestNoCommandRepeatsNameValue.
type echoCase []string

// nameValueCases gives every kx command (hidden ones included) a NAME=VALUE
// word: as its first and second argument, as the value of each of its
// options that takes one (its own and the ones every command has), and in
// an option the parser can't read (--=word, ---word). Each command also runs
// with nothing added, for the setups whose word is in the environment.
func nameValueCases(word string) []echoCase {
	var out []echoCase
	var walk func(c *cobra.Command)
	walk = func(c *cobra.Command) {
		path := strings.Fields(c.CommandPath())[1:]
		with := func(extra ...string) echoCase {
			return append(append(echoCase{}, path...), extra...)
		}
		if c.Runnable() {
			out = append(out, with(), with(word), with("x", word), with("--="+word), with("---"+word))
			c.Flags().VisitAll(func(f *pflag.Flag) {
				if f.Value.Type() != "bool" {
					out = append(out, with("--"+f.Name, word), with("--"+f.Name+"="+word))
				}
			})
			c.InheritedFlags().VisitAll(func(f *pflag.Flag) {
				if f.Value.Type() != "bool" {
					out = append(out, with("--"+f.Name, word))
				}
			})
		}
		for _, sub := range c.Commands() {
			walk(sub)
		}
	}
	walk(newRoot(&App{}))
	return out
}

// No command repeats a word with "=" in it, typed as an argument or as an
// option's value: it may be NAME=VALUE that took another word's place
// (kx env set --app $APP DB_URL=$DB_URL with $APP empty). Nor does kx
// repeat an app or organization name with "=" in it from KX_APP or
// KX_ORG. Every command, logged in and linked (with and without --json),
// with KX_TOKEN set, and on a terminal with no login (kx logs in first).
func TestNoCommandRepeatsNameValue(t *testing.T) {
	const word = "API_KEY=" + secretValue
	setups := []struct {
		name  string
		json  bool
		setup func(h *harness)
	}{
		{"logged in", false, func(h *harness) {
			h.loginAs("acme-corp", tokCorp, &dec11)
			h.link("shop-api", appShopID, "acme-corp")
			h.canConfigure(tokCorp)
		}},
		{"logged in --json", true, func(h *harness) {
			h.loginAs("acme-corp", tokCorp, &dec11)
			h.link("shop-api", appShopID, "acme-corp")
			h.canConfigure(tokCorp)
		}},
		{"KX_TOKEN", false, func(h *harness) {
			h.env["KX_TOKEN"] = tokCorp
			h.canConfigure(tokCorp)
		}},
		{"no login, terminal", false, func(h *harness) {
			h.link("shop-api", appShopID, "acme-corp")
			h.tty, h.password = true, tokCorp
		}},
		{"KX_APP", false, func(h *harness) {
			h.loginAs("acme-corp", tokCorp, &dec11)
			h.env["KX_APP"] = word
		}},
		{"KX_ORG", false, func(h *harness) {
			h.loginAs("acme-corp", tokCorp, &dec11)
			h.env["KX_ORG"] = word
		}},
	}
	for _, s := range setups {
		for _, args := range nameValueCases(word) {
			if s.json {
				args = append(args, "--json")
			}
			h := newHarness(t)
			s.setup(h)
			h.run(args...)
			if all := h.out.String() + h.err.String(); strings.Contains(all, secretValue) {
				t.Errorf("%s: kx %s repeated the value:\n%s", s.name, strings.Join(args, " "), strings.ReplaceAll(all, secretValue, "<SECRET>"))
			}
		}
	}
}

// dbURL is a NAME=VALUE that took another word's place: kx env set --app
// $APP DB_URL=$DB_URL, with $APP empty, gives --app the variable.
const dbURL = "DB_URL=postgres://u:" + secretValue + "@h/db"

// given is kx's answer to a word with "=" in it given to where.
func given(where, fix string) string {
	return where + " was given NAME=VALUE (kx doesn't show it: it may be a secret).\n" + fix + "\n"
}

// givenJSON is given with --json.
func givenJSON(where, fix string) string {
	return `{"error":{"code":"usage","message":"` + where + ` was given NAME=VALUE (kx doesn't show it: it may be a secret).","fix":"` + fix + `"}}` + "\n"
}

// No option of kx env takes a value with "=" in it, and no --app or --org
// does on any command: kx refuses it before anything else, without
// repeating it.
func TestNameValue_OptionsRefused(t *testing.T) {
	checkUsage(t, []usageCase{
		{[]string{"env", "set", "--app", dbURL, "LOG_LEVEL=debug"}, given("kx env set --app", "See examples: kx env set --help")},
		{[]string{"env", "set", "--app=" + dbURL, "LOG_LEVEL=debug"}, given("kx env set --app", "See examples: kx env set --help")},
		{[]string{"env", "set", "--from-file", dbURL}, given("kx env set --from-file", "See examples: kx env set --help")},
		{[]string{"env", "set", "LOG_LEVEL=debug", "--timeout", dbURL}, given("kx env set --timeout", "See examples: kx env set --help")},
		{[]string{"env", "set", "LOG_LEVEL=debug", "--api-url", dbURL}, given("kx env set --api-url", "See examples: kx env set --help")},
		{[]string{"env", "unset", "OLD_FLAG", "--app", dbURL}, given("kx env unset --app", "See examples: kx env unset --help")},
		{[]string{"env", "--app", dbURL}, given("kx env --app", "See examples: kx env --help")},
		{[]string{"env", "list", "--app", dbURL}, given("kx env list --app", "See examples: kx env list --help")},
		{[]string{"env", "--org", dbURL}, given("kx env --org", "See examples: kx env --help")},
		{[]string{"env", "set", "--app", dbURL, "LOG_LEVEL=debug", "--json"}, givenJSON("kx env set --app", "See examples: kx env set --help")},
		{[]string{"env", "list", "--org", dbURL, "--json"}, givenJSON("kx env list --org", "See examples: kx env list --help")},

		{[]string{"status", "--app", dbURL}, given("kx status --app", "See examples: kx status --help")},
		{[]string{"logs", "--org=" + dbURL}, given("kx logs --org", "See examples: kx logs --help")},
		{[]string{"deploy", "--app", dbURL}, given("kx deploy --app", "See examples: kx deploy --help")},
		{[]string{"token", "list", "--app", dbURL}, given("kx token list --app", "See examples: kx token list --help")},
		{[]string{"login", "--org", dbURL}, given("kx login --org", "See examples: kx login --help")},
		{[]string{"logout", "--org", dbURL}, given("kx logout --org", "See examples: kx logout --help")},
		{[]string{"--org", dbURL}, given("kx --org", "See examples: kx --help")},
		{[]string{"status", "--org", dbURL, "--json"}, givenJSON("kx status --org", "See examples: kx status --help")},

		// Elsewhere an option's value with "=" in it is repeated as before.
		{[]string{"logs", "--since", "a=b"}, "kx logs --since takes a length of time like 30m, 2h or 2d.\nRun: kx logs --since 2h\n"},
	})
}

// An argument, or another option's value, with "=" in it that kx can't
// use is never repeated.
func TestNameValue_ArgumentsAndValuesNotRepeated(t *testing.T) {
	checkUsage(t, []usageCase{
		{[]string{"link", dbURL}, given("kx link", "See your apps: kx apps list")},
		{[]string{"apps", "get", dbURL}, given("kx apps get", "See examples: kx apps get --help")},
		{[]string{"deploy", "--tag", dbURL}, given("kx deploy --tag", "Run: kx deploy --tag 1.4.0")},
		{[]string{"deploy", "--repository", dbURL}, given("kx deploy --repository", "Run: kx deploy --repository shop-frontend")},
		// A whole image name's fix would repeat its end.
		{[]string{"deploy", "--repository", "registry.kubernetix.ai/acme-corp/" + dbURL}, given("kx deploy --repository", "Run: kx deploy --repository shop-frontend")},
		{[]string{"deploy", "--image", dbURL}, given("kx deploy --image", "Run: kx deploy --image registry.kubernetix.ai/<org>/<app>@sha256:<digest>")},
		{[]string{"deploy", "--build", dbURL}, "There's no folder at the --build path (kx doesn't show it: it may be a secret).\nCheck the --build path, then run kx deploy again.\n"},
		{[]string{"deploy", "--dockerfile", dbURL}, "There's no Dockerfile at the --dockerfile path (kx doesn't show it: it may be a secret).\nCheck the --dockerfile path, then run kx deploy again.\n"},
		{[]string{"link", dbURL, "--json"}, givenJSON("kx link", "See your apps: kx apps list")},
		{[]string{"deploy", "--tag", dbURL, "--json"}, givenJSON("kx deploy --tag", "Run: kx deploy --tag 1.4.0")},

		// Words without "=" are repeated as in 1.1.0.
		{[]string{"link", "My App"}, "\"My App\" isn't an app name; app names look like shop-api.\nSee your apps: kx apps list\n"},
		{[]string{"deploy", "--tag", "-bad"}, "\"-bad\" isn't an image tag: use up to 128 letters, digits, _ . and -, starting with a letter, digit or _.\nRun: kx deploy --tag 1.4.0\n"},
		{[]string{"deploy", "--image", "Not An Image"}, "\"Not An Image\" isn't an image name.\nRun: kx deploy --image registry.kubernetix.ai/<org>/<app>@sha256:<digest>\n"},
	})
	h := newHarness(t)
	h.link("shop-api", appShopID, "acme-corp")
	h.expect(h.run("deploy", "--build", "no-such-folder"), 2)
	if want := "There's no folder " + filepath.Join(h.dir, "no-such-folder") + " to build.\n"; !strings.HasPrefix(h.err.String(), want) {
		t.Fatalf("stderr = %q, want %q first", h.err.String(), want)
	}
	h.expect(h.run("deploy", "--dockerfile", "no-such-file"), 2)
	if want := "There's no Dockerfile at " + filepath.Join(h.dir, "no-such-file") + ".\n"; !strings.HasPrefix(h.err.String(), want) {
		t.Fatalf("stderr = %q, want %q first", h.err.String(), want)
	}
}

// kx completion's shells take no arguments, and say so like every kx
// command (exit 2), instead of an unexpected problem repeating the word.
func TestCompletionShells_NoArguments(t *testing.T) {
	var cases []usageCase
	for _, sh := range []string{"bash", "zsh", "fish", "powershell"} {
		cases = append(cases,
			usageCase{[]string{"completion", sh, dbURL}, "kx completion " + sh + " takes no arguments.\nSee examples: kx completion " + sh + " --help\n"},
			usageCase{[]string{"completion", sh, "extra"}, "kx completion " + sh + " takes no arguments.\nSee examples: kx completion " + sh + " --help\n"})
	}
	cases = append(cases, usageCase{[]string{"completion", "bash", dbURL, "--json"}, `{"error":{"code":"usage","message":"kx completion bash takes no arguments.","fix":"See examples: kx completion bash --help"}}` + "\n"})
	checkUsage(t, cases)
	h := newHarness(t)
	h.expect(h.run("completion", "bash", "--help"), 0)
	if !strings.Contains(h.out.String(), "Usage:\n  kx completion bash") {
		t.Fatalf("kx completion bash --help printed:\n%s", h.out.String())
	}
	// The script goes to kx's standard output.
	h.expect(h.run("completion", "bash"), 0)
	if !strings.Contains(h.out.String(), "# bash completion V2 for kx") {
		t.Fatalf("kx completion bash printed:\n%.300s", h.out.String())
	}
}

// An app or organization name with "=" in it from KX_APP or KX_ORG is
// refused before kx logs in or asks Kubernetix anything.
func TestNameValue_FromEnvironment(t *testing.T) {
	for _, tc := range []struct {
		env  string
		args []string
		want string
	}{
		{"KX_APP", []string{"status"}, "KX_APP holds NAME=VALUE (kx doesn't show it: it may be a secret).\nSet KX_APP to the app's name, or unset it.\n"},
		{"KX_APP", []string{"env", "set", "LOG_LEVEL=debug"}, "KX_APP holds NAME=VALUE (kx doesn't show it: it may be a secret).\nSet KX_APP to the app's name, or unset it.\n"},
		{"KX_ORG", []string{"logs"}, "KX_ORG holds NAME=VALUE (kx doesn't show it: it may be a secret).\nSet KX_ORG to the organization's name, or unset it.\n"},
		{"KX_ORG", []string{"token", "revoke", "ci"}, "KX_ORG holds NAME=VALUE (kx doesn't show it: it may be a secret).\nSet KX_ORG to the organization's name, or unset it.\n"},
	} {
		h := newHarness(t)
		h.link("shop-api", appShopID, "acme-corp")
		h.env[tc.env] = dbURL
		h.tty, h.password = true, tokCorp
		code := h.run(tc.args...)
		if code != 2 || h.err.String() != tc.want || h.out.String() != "" {
			t.Errorf("%s: kx %s: exit %d\nstderr %q\nwant   %q\nstdout %q", tc.env, strings.Join(tc.args, " "), code, h.err.String(), tc.want, h.out.String())
		}
		if len(h.opened) != 0 || len(h.api.got()) != 0 {
			t.Errorf("%s: kx %s opened %v, asked Kubernetix %v", tc.env, strings.Join(tc.args, " "), h.opened, h.api.got())
		}
	}
}

// kx token revoke takes a token's name, which can have "=" in it: kx looks
// it up, but doesn't repeat it when it matches none, or several.
func TestTokenRevoke_NameValueNotRepeated(t *testing.T) {
	h := newHarness(t)
	h.loginAs("acme-corp", tokCorp, &dec11)
	h.api.tokens = []apiToken{
		{ID: "tok-a", Name: "ci=" + secretValue, Prefix: "kx_aaaaaaaa", Scope: "org", Permissions: []string{"deploy"}, Status: "active"},
		{ID: "tok-b", Name: "ci=" + secretValue, Prefix: "kx_bbbbbbbb", Scope: "org", Permissions: []string{"deploy"}, Status: "active"},
	}
	h.expect(h.run("token", "revoke", "ci="+secretValue, "--yes"), 2)
	if want := "2 tokens have the name kx token revoke was given (kx doesn't show it: it may be a secret).\nRevoke one by its prefix (see kx token list): kx token revoke <prefix>\n"; h.err.String() != want {
		t.Fatalf("stderr = %q, want %q", h.err.String(), want)
	}
	h.expect(h.run("token", "revoke", "cd="+secretValue, "--yes"), 4)
	if want := "There's no token by that name in acme-corp (kx doesn't show it: it may be a secret).\nSee your tokens: kx token list\n"; h.err.String() != want {
		t.Fatalf("stderr = %q, want %q", h.err.String(), want)
	}
	h.expect(h.run("token", "revoke", "cd="+secretValue, "--yes", "--json"), 4)
	h.noSecrets(secretValue)
	// Without "=", as in 1.1.0.
	h.expect(h.run("token", "revoke", "kx_nothere", "--yes"), 4)
	if want := "There's no token kx_nothere in acme-corp.\nSee your tokens: kx token list\n"; h.err.String() != want {
		t.Fatalf("stderr = %q, want %q", h.err.String(), want)
	}
}

// --timeout's message names the command it was given to, and its fix
// keeps the change: "Run: kx scale --timeout 20m" would drop it.
func TestTimeout_NamesTheCommand(t *testing.T) {
	const takes = " --timeout takes a length of time from 10s to 24h, like 18m or 1h.\n"
	checkUsage(t, []usageCase{
		{[]string{"env", "set", "LOG_LEVEL=debug", "--timeout", "soon"}, "kx env set" + takes + "Run kx env set again with a length of time, like --timeout 20m.\n"},
		{[]string{"env", "unset", "OLD_FLAG", "--timeout", "1s"}, "kx env unset" + takes + "Run kx env unset again with a length of time, like --timeout 20m.\n"},
		{[]string{"scale", "3", "--timeout", "48h"}, "kx scale" + takes + "Run kx scale again with a length of time, like --timeout 20m.\n"},
		{[]string{"deploy", "--timeout", "soon"}, "kx deploy" + takes + "Run: kx deploy --timeout 20m\n"},
	})
	h := configured(t)
	h.expect(h.run("scale", "3", "--timeout", "soon", "--json"), 2)
	if !strings.Contains(h.out.String(), `"message":"kx scale --timeout takes a length of time from 10s to 24h, like 18m or 1h.","fix":"Run kx scale again with a length of time, like --timeout 20m."`) {
		t.Fatalf("json = %s", h.out.String())
	}
}

// flagError reads the parser's typed errors; an error of another kind
// keeps the parser's message, except on a command with sensitiveArgs,
// where kx can't tell what it would repeat.
func TestFlagError_OtherErrors(t *testing.T) {
	root := newRoot(&App{})
	odd := errors.New("strange trouble with " + secretValue)
	for _, tc := range []struct {
		path []string
		want string
	}{
		{[]string{"env", "set"}, "kx env set can't read one of its options (kx doesn't show it: it may be a secret)."},
		{[]string{"env"}, "kx env can't read one of its options (kx doesn't show it: it may be a secret)."},
		{[]string{"status"}, "parsing: strange trouble with " + secretValue + "."},
	} {
		c, _, err := root.Find(tc.path)
		if err != nil {
			t.Fatal(err)
		}
		var u *kxerr.Usage
		if err := flagError(c, fmt.Errorf("parsing: %w", odd)); !errors.As(err, &u) || u.What != tc.want {
			t.Errorf("kx %v: %v, want %q", tc.path, err, tc.want)
		}
	}
}

// --from-file takes a file's path, which can have "=" in it: a file that
// exists is read; a path with "=" that isn't a file is refused like any
// kx env option's value with "=" in it, without repeating it.
func TestEnvSet_FromFilePathWithEquals(t *testing.T) {
	h := configured(t)
	if err := os.MkdirAll(filepath.Join(h.dir, "region=eu"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(h.dir, "region=eu", "prod.env"), []byte("LOG_LEVEL=info\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	h.expect(h.run("env", "set", "--from-file", "region=eu/prod.env", "--no-deploy"), 0)
	if len(h.api.envPatches) != 1 || fmt.Sprint(h.api.envPatches[0]) != "map[set:map[LOG_LEVEL:info]]" {
		t.Fatalf("PATCH env bodies = %v", h.api.envPatches)
	}
	h.expect(h.run("env", "set", "--from-file="+filepath.Join(h.dir, "region=eu", "prod.env"), "--no-deploy"), 0)
	if len(h.api.envPatches) != 2 {
		t.Fatalf("PATCH env bodies = %v", h.api.envPatches)
	}
	// Only --from-file takes a path: --app naming that file is refused.
	h.expect(h.run("env", "set", "--app", "region=eu/prod.env", "LOG_LEVEL=debug", "--no-deploy"), 2)
	if want := given("kx env set --app", "See examples: kx env set --help"); h.err.String() != want {
		t.Errorf("--app region=eu/prod.env: stderr = %q, want %q", h.err.String(), want)
	}
	// A path that isn't a file: not read, not repeated.
	for _, path := range []string{"region=eu/missing.env", "region=eu", "API_KEY=" + secretValue} {
		h.expect(h.run("env", "set", "--from-file", path, "--no-deploy"), 2)
		if want := given("kx env set --from-file", "See examples: kx env set --help"); h.err.String() != want {
			t.Errorf("--from-file %s: stderr = %q, want %q", path, h.err.String(), want)
		}
	}
	h.noSecrets(secretValue)
	if len(h.api.envPatches) != 2 {
		t.Fatalf("changed the app after a refused --from-file: %v", h.api.envPatches)
	}
}
