package cmd

import (
	"errors"
	"io"
	"sort"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/kubernetix-ai/kx/internal/kxerr"
	"github.com/kubernetix-ai/kx/internal/version"
)

// usageCase is one kx command line that is a mistake in how kx was called:
// kx answers with exit 2 and exactly two lines on standard error (what
// happened, then the one thing to do), or with --json, one error object on
// standard output.
type usageCase struct {
	args []string
	want string // the two lines, or the JSON line with --json
}

func checkUsage(t *testing.T, cases []usageCase) {
	t.Helper()
	for _, tc := range cases {
		h := newHarness(t)
		h.loginAs("acme-corp", tokCorp, &dec11)
		h.link("shop-api", appShopID, "acme-corp")
		if code := h.run(tc.args...); code != 2 {
			t.Errorf("kx %s: exit code %d, want 2\nstdout: %q\nstderr: %q", strings.Join(tc.args, " "), code, h.out.String(), h.err.String())
			continue
		}
		got, other := h.err.String(), h.out.String()
		if hasJSONFlag(tc.args) {
			got, other = other, got
		}
		if got != tc.want || other != "" {
			t.Errorf("kx %s:\n got %q (other stream %q)\nwant %q", strings.Join(tc.args, " "), got, other, tc.want)
		}
		if reqs := h.api.got(); len(reqs) != 0 {
			t.Errorf("kx %s asked Kubernetix %v", strings.Join(tc.args, " "), reqs)
		}
	}
}

// A mistyped sub-command of a command group is named as such, with the
// closest sub-command, like a mistyped command.
func TestUnknownSubcommand(t *testing.T) {
	checkUsage(t, []usageCase{
		{[]string{"token", "lst"}, "kx token has no command called \"lst\".\nDid you mean: kx token list\n"},
		{[]string{"token", "revok", "kx_AbCdEfGh"}, "kx token has no command called \"revok\".\nDid you mean: kx token revoke\n"},
		{[]string{"token", "rev"}, "kx token has no command called \"rev\".\nDid you mean: kx token revoke\n"}, // a prefix
		{[]string{"token", "LIST"}, "kx token has no command called \"LIST\".\nDid you mean: kx token list\n"},
		{[]string{"apps", "lst"}, "kx apps has no command called \"lst\".\nDid you mean: kx apps list\n"},
		{[]string{"apps", "gte", "shop-api"}, "kx apps has no command called \"gte\".\nDid you mean: kx apps get\n"},
		{[]string{"completion", "bsh"}, "kx completion has no command called \"bsh\".\nDid you mean: kx completion bash\n"},

		// Nothing close: list the group's commands and point to its examples.
		{[]string{"apps", "show"}, "kx apps has no command called \"show\".\nCommands: list, get. See examples: kx apps --help\n"},
		{[]string{"token", "frobnicate"}, "kx token has no command called \"frobnicate\".\nCommands: list, revoke. See examples: kx token --help\n"},
		{[]string{"completion", "nope"}, "kx completion has no command called \"nope\".\nCommands: bash, zsh, fish, powershell. See examples: kx completion --help\n"},
		// kx token create is hidden: never suggested or listed.
		{[]string{"token", "creat"}, "kx token has no command called \"creat\".\nCommands: list, revoke. See examples: kx token --help\n"},

		// The same in --json.
		{[]string{"token", "lst", "--json"}, `{"error":{"code":"usage","message":"kx token has no command called \"lst\".","fix":"Did you mean: kx token list"}}` + "\n"},
		{[]string{"apps", "show", "--json"}, `{"error":{"code":"usage","message":"kx apps has no command called \"show\".","fix":"Commands: list, get. See examples: kx apps --help"}}` + "\n"},
	})
}

// Every command with sub-commands answers a mistyped one, so a group added
// later gets this too.
func TestUnknownSubcommand_EveryGroup(t *testing.T) {
	var groups []string
	var walk func(c *cobra.Command)
	walk = func(c *cobra.Command) {
		for _, sub := range c.Commands() {
			if sub.HasSubCommands() {
				groups = append(groups, strings.TrimPrefix(sub.CommandPath(), "kx "))
			}
			walk(sub)
		}
	}
	walk(newRoot(&App{}))
	sort.Strings(groups)
	if strings.Join(groups, ",") != "apps,completion,env,token" {
		t.Fatalf("command groups = %v, want apps, completion, env and token", groups)
	}
	for _, g := range groups {
		args := append(strings.Fields(g), "zzqqxx")
		h := newHarness(t)
		h.expect(h.run(args...), 2)
		want := "kx " + g + " has no command called \"zzqqxx\".\n"
		if g == "env" { // a word kx env can't match may be a value: never repeated
			want = "kx env has no command called that (kx doesn't show it: it may be a secret).\n"
		}
		if !strings.HasPrefix(h.err.String(), want) || !strings.HasSuffix(h.err.String(), ". See examples: kx "+g+" --help\n") {
			t.Errorf("kx %s zzqqxx: stderr = %q", g, h.err.String())
		}
	}
}

// kx env's sub-commands are suggested like every group's, the nearest one
// first. An argument of kx env may be a value typed without kx env set, so a
// word kx can't match to one of its commands is never repeated; nor, on any
// command, a word with "=" in it (NAME=VALUE).
func TestUnknownSubcommand_Env(t *testing.T) {
	const hidden = "kx env has no command called that (kx doesn't show it: it may be a secret).\n"
	const envCommands = "Commands: list, set, unset. See examples: kx env --help\n"
	checkUsage(t, []usageCase{
		{[]string{"env", "lst"}, "kx env has no command called \"lst\".\nDid you mean: kx env list\n"},
		{[]string{"env", "sett", "LOG_LEVEL=debug"}, "kx env has no command called \"sett\".\nDid you mean: kx env set\n"},
		{[]string{"env", "UNSET", "OLD_FLAG"}, "kx env has no command called \"UNSET\".\nDid you mean: kx env unset\n"},
		// The nearest wins: unst is one letter from unset and two from list;
		// st is one from set and two from list.
		{[]string{"env", "unst", "OLD_FLAG"}, "kx env has no command called \"unst\".\nDid you mean: kx env unset\n"},
		{[]string{"env", "st", "LOG_LEVEL=debug"}, "kx env has no command called \"st\".\nDid you mean: kx env set\n"},

		// A value typed without kx env set is never repeated.
		{[]string{"env", "API_KEY=" + secretValue}, hidden + envCommands},
		{[]string{"env", secretValue}, hidden + envCommands},
		{[]string{"env", "zzqqxx"}, hidden + envCommands},
		{[]string{"env", "API_KEY=" + secretValue, "--json"}, `{"error":{"code":"usage","message":"kx env has no command called that (kx doesn't show it: it may be a secret).","fix":"Commands: list, set, unset. See examples: kx env --help"}}` + "\n"},
		{[]string{"env", secretValue, "--json"}, `{"error":{"code":"usage","message":"kx env has no command called that (kx doesn't show it: it may be a secret).","fix":"Commands: list, set, unset. See examples: kx env --help"}}` + "\n"},

		// NAME=VALUE is never repeated, whatever the command.
		{[]string{"API_KEY=" + secretValue}, "kx has no command called that (kx doesn't show it: it may be a secret).\nSee every command: kx --help\n"},
		{[]string{"token", "API_KEY=" + secretValue}, "kx token has no command called that (kx doesn't show it: it may be a secret).\nCommands: list, revoke. See examples: kx token --help\n"},
		{[]string{"apps", "API_KEY=" + secretValue}, "kx apps has no command called that (kx doesn't show it: it may be a secret).\nCommands: list, get. See examples: kx apps --help\n"},
		// kx token and kx apps aren't sensitiveArgs: any other word is repeated, as in 1.1.0.
		{[]string{"token", "frobnicate"}, "kx token has no command called \"frobnicate\".\nCommands: list, revoke. See examples: kx token --help\n"},
		{[]string{"apps", "show"}, "kx apps has no command called \"show\".\nCommands: list, get. See examples: kx apps --help\n"},
	})
}

// The options kx env and kx scale have are suggested like every other
// option, and a value typed after a mistyped option is never repeated.
func TestUnknownFlag_Suggests_EnvAndScale(t *testing.T) {
	checkUsage(t, []usageCase{
		{[]string{"env", "set", "API_KEY", "--stdn"}, "kx env set doesn't have a --stdn option.\nDid you mean: --stdin\n"},
		{[]string{"env", "set", "--from-fle", ".env"}, "kx env set doesn't have a --from-fle option.\nDid you mean: --from-file\n"},
		{[]string{"env", "set", "A=", "--allowempty"}, "kx env set doesn't have a --allowempty option.\nDid you mean: --allow-empty\n"},
		{[]string{"env", "set", "A=1", "--no-deplyo"}, "kx env set doesn't have a --no-deplyo option.\nDid you mean: --no-deploy\n"},
		{[]string{"env", "unset", "OLD_FLAG", "--nowait"}, "kx env unset doesn't have a --nowait option.\nDid you mean: --no-wait\n"},
		{[]string{"env", "--ap", "shop-api"}, "kx env doesn't have a --ap option.\nDid you mean: --app\n"},
		{[]string{"env", "list", "--ap", "shop-api"}, "kx env list doesn't have a --ap option.\nDid you mean: --app\n"},
		{[]string{"scale", "3", "--no-deplyo"}, "kx scale doesn't have a --no-deplyo option.\nDid you mean: --no-deploy\n"},
		{[]string{"scale", "3", "--timout", "5m"}, "kx scale doesn't have a --timout option.\nDid you mean: --timeout\n"},
		{[]string{"env", "set", "API_KEY", "--stdn=" + secretValue}, "kx env set doesn't have a --stdn option.\nDid you mean: --stdin\n"},
		{[]string{"env", "set", "-stdin=" + secretValue}, "kx env set doesn't have a -s option.\nDid you mean: --stdin\n"},
		{[]string{"env", "set", "API_KEY", "--stdn", "--json"}, `{"error":{"code":"usage","message":"kx env set doesn't have a --stdn option.","fix":"Did you mean: --stdin"}}` + "\n"},
	})
}

// An option that is on or off never repeats a value it was given, on any
// command: on kx env set it can be a secret (--stdin=<value>). Nor does kx
// env repeat an option it can't read.
func TestInvalidFlagValue_NeverShown(t *testing.T) {
	const hidden = " takes only true or false (kx doesn't show what it was given: it may be a secret).\n"
	checkUsage(t, []usageCase{
		{[]string{"env", "set", "API_KEY", "--stdin=" + secretValue}, "kx env set --stdin" + hidden + "See examples: kx env set --help\n"},
		{[]string{"env", "set", "API_KEY", `--stdin=a"b\c`}, "kx env set --stdin" + hidden + "See examples: kx env set --help\n"},
		{[]string{"env", "set", "A=", "--allow-empty=" + secretValue}, "kx env set --allow-empty" + hidden + "See examples: kx env set --help\n"},
		{[]string{"env", "set", "A=1", "--no-deploy=" + secretValue}, "kx env set --no-deploy" + hidden + "See examples: kx env set --help\n"},
		{[]string{"env", "unset", "OLD_FLAG", "--no-wait=" + secretValue}, "kx env unset --no-wait" + hidden + "See examples: kx env unset --help\n"},
		{[]string{"scale", "3", "--no-deploy=" + secretValue}, "kx scale --no-deploy" + hidden + "See examples: kx scale --help\n"},
		{[]string{"deploy", "--no-wait=" + secretValue}, "kx deploy --no-wait" + hidden + "See examples: kx deploy --help\n"},
		{[]string{"logs", "-f=" + secretValue}, "kx logs --follow" + hidden + "See examples: kx logs --help\n"},
		{[]string{"rollback", "--yes=" + secretValue}, "kx rollback --yes" + hidden + "See examples: kx rollback --help\n"},
		{[]string{"--version=" + secretValue}, "kx --version" + hidden + "See examples: kx --help\n"},
		{[]string{"env", "set", "API_KEY", "--stdin=" + secretValue, "--json"}, `{"error":{"code":"usage","message":"kx env set --stdin takes only true or false (kx doesn't show what it was given: it may be a secret).","fix":"See examples: kx env set --help"}}` + "\n"},

		// An option kx can't read: on kx env not repeated; elsewhere as in 1.1.0.
		{[]string{"env", "set", "API_KEY", "--=" + secretValue}, "kx env set can't read one of its options (kx doesn't show it: it may be a secret).\nSee examples: kx env set --help\n"},
		{[]string{"env", "set", "---stdin=" + secretValue}, "kx env set can't read one of its options (kx doesn't show it: it may be a secret).\nSee examples: kx env set --help\n"},
		{[]string{"env", "set", "---" + secretValue}, "kx env set can't read one of its options (kx doesn't show it: it may be a secret).\nSee examples: kx env set --help\n"}, // no "=" in it
		{[]string{"env", "--=" + secretValue, "--json"}, `{"error":{"code":"usage","message":"kx env can't read one of its options (kx doesn't show it: it may be a secret).","fix":"See examples: kx env --help"}}` + "\n"},
		// Elsewhere it isn't repeated when it has "=" in it (it may be a
		// secret: --=$TOKEN), and is otherwise as the parser says it.
		{[]string{"deploy", "--=x"}, "kx deploy can't read one of its options (kx doesn't show it: it may be a secret).\nSee examples: kx deploy --help\n"},
		{[]string{"deploy", "--=API_KEY=" + secretValue}, "kx deploy can't read one of its options (kx doesn't show it: it may be a secret).\nSee examples: kx deploy --help\n"},
		{[]string{"status", "---API_KEY=" + secretValue}, "kx status can't read one of its options (kx doesn't show it: it may be a secret).\nSee examples: kx status --help\n"},
		{[]string{"logs", "--=" + secretValue, "--json"}, `{"error":{"code":"usage","message":"kx logs can't read one of its options (kx doesn't show it: it may be a secret).","fix":"See examples: kx logs --help"}}` + "\n"},
		{[]string{"deploy", "---image"}, "bad flag syntax: ---image.\nSee examples: kx deploy --help\n"},
	})
}

// A value an option can't take is repeated (kx has only on/off and text
// options today), except on a sensitiveArgs group and the commands under
// it. kx env has no such option, so a command tree stands in.
func TestInvalidFlagValue_SensitiveCommands(t *testing.T) {
	var n int
	noop := func(*cobra.Command, []string) error { return nil }
	root := &cobra.Command{Use: "kx", SilenceErrors: true, SilenceUsage: true}
	root.SetFlagErrorFunc(flagError)
	plain := &cobra.Command{Use: "plain", RunE: noop}
	plain.Flags().IntVar(&n, "count", 0, "")
	group := &cobra.Command{Use: "group", RunE: noop, Annotations: map[string]string{sensitiveArgs: "true"}}
	group.Flags().IntVar(&n, "count", 0, "")
	leaf := &cobra.Command{Use: "leaf", RunE: noop}
	leaf.Flags().IntVar(&n, "count", 0, "")
	group.AddCommand(leaf)
	root.AddCommand(plain, group)
	run := func(args ...string) string {
		root.SetArgs(args)
		root.SetOut(io.Discard)
		root.SetErr(io.Discard)
		var u *kxerr.Usage
		if err := root.Execute(); !errors.As(err, &u) {
			t.Fatalf("kx %v: %v, want a usage error", args, err)
		}
		return u.What + "\n" + u.Fix
	}
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"plain", "--count=abc"}, "kx plain --count doesn't take \"abc\".\nSee examples: kx plain --help"},
		{[]string{"group", "--count=" + secretValue}, "kx group --count doesn't take that value (kx doesn't show it: it may be a secret).\nSee examples: kx group --help"},
		{[]string{"group", "leaf", "--count=" + secretValue}, "kx group leaf --count doesn't take that value (kx doesn't show it: it may be a secret).\nSee examples: kx group leaf --help"},
	} {
		if got := run(tc.args...); got != tc.want {
			t.Errorf("kx %v:\n got %q\nwant %q", tc.args, got, tc.want)
		}
	}
}

// A command group run on its own does what it did before: kx apps lists the
// apps; kx token and kx completion show their help.
func TestCommandGroup_NoArguments(t *testing.T) {
	h := newHarness(t)
	h.loginAs("acme-corp", tokCorp, &dec11)
	h.expect(h.run("apps", "list"), 0)
	list := h.out.String()
	h.expect(h.run("apps"), 0)
	if h.out.String() != list || list == "" || h.err.String() != "" {
		t.Fatalf("kx apps: stdout %q stderr %q, want kx apps list's %q", h.out.String(), h.err.String(), list)
	}
	for _, g := range []string{"token", "completion"} {
		h.expect(h.run(g, "--help"), 0)
		help := h.out.String()
		h.expect(h.run(g), 0)
		if h.out.String() != help || !strings.Contains(help, "Usage:") || h.err.String() != "" {
			t.Errorf("kx %s: stdout %q stderr %q, want its help %q", g, h.out.String(), h.err.String(), help)
		}
	}
}

// Messages that were already right stay exactly as they were.
func TestUsage_Unchanged(t *testing.T) {
	checkUsage(t, []usageCase{
		{[]string{"deplyo"}, "kx has no command called \"deplyo\".\nDid you mean: kx deploy\n"},
		{[]string{"frobnicate"}, "kx has no command called \"frobnicate\".\nSee every command: kx --help\n"},
		{[]string{"statsu", "--json"}, `{"error":{"code":"usage","message":"kx has no command called \"statsu\".","fix":"Did you mean: kx status"}}` + "\n"},
		{[]string{"rollback", "extra"}, "kx rollback takes no arguments.\nSee examples: kx rollback --help\n"},
		{[]string{"token", "list", "extra"}, "kx token list takes no arguments.\nSee examples: kx token list --help\n"},
		{[]string{"apps", "get"}, "kx apps get needs an app name.\nSee examples: kx apps get --help\n"},
		{[]string{"version", "extra"}, "kx version takes no arguments.\nSee examples: kx version --help\n"},
		{[]string{"logs", "--since", "banana"}, "kx logs --since takes a length of time like 30m, 2h or 2d.\nRun: kx logs --since 2h\n"},
		{[]string{"logs", "--since"}, "kx logs --since needs a value.\nSee examples: kx logs --help\n"},
		// Changed in 1.2.0: an on/off option never repeats the value it was given.
		{[]string{"logs", "--follow=maybe"}, "kx logs --follow takes only true or false (kx doesn't show what it was given: it may be a secret).\nSee examples: kx logs --help\n"},
		{[]string{"rollback"}, "kx rollback needs --yes when it can't ask first.\nRun: kx rollback --yes\n"},
	})
}

// An unknown option gets the closest one the command has, by the rule kx
// uses for commands: at most two letters different, or the start of a name.
func TestUnknownFlag_Suggests(t *testing.T) {
	checkUsage(t, []usageCase{
		{[]string{"deploy", "--imgae", "nginx"}, "kx deploy doesn't have a --imgae option.\nDid you mean: --image\n"},
		{[]string{"deploy", "--imgae=nginx"}, "kx deploy doesn't have a --imgae option.\nDid you mean: --image\n"},
		{[]string{"deploy", "--nowait"}, "kx deploy doesn't have a --nowait option.\nDid you mean: --no-wait\n"},
		{[]string{"deploy", "--buidl", "./api"}, "kx deploy doesn't have a --buidl option.\nDid you mean: --build\n"},          // two letters off
		{[]string{"deploy", "--imaxx", "x"}, "kx deploy doesn't have a --imaxx option.\nDid you mean: --image\n"},              // two letters swapped for others
		{[]string{"deploy", "--bxxxd", "./api"}, "kx deploy doesn't have a --bxxxd option.\nSee examples: kx deploy --help\n"}, // three
		{[]string{"deploy", "--dock", "x"}, "kx deploy doesn't have a --dock option.\nDid you mean: --dockerfile\n"},           // a prefix
		{[]string{"deploy", "--IMAGE", "x"}, "kx deploy doesn't have a --IMAGE option.\nDid you mean: --image\n"},
		{[]string{"logs", "--sincee", "2h"}, "kx logs doesn't have a --sincee option.\nDid you mean: --since\n"},
		{[]string{"logs", "--folow"}, "kx logs doesn't have a --folow option.\nDid you mean: --follow\n"},
		{[]string{"login", "--token-stdn"}, "kx login doesn't have a --token-stdn option.\nDid you mean: --token-stdin\n"},
		{[]string{"login", "--expire", "1d"}, "kx login doesn't have a --expire option.\nDid you mean: --expires\n"},
		{[]string{"status", "--jsno"}, "kx status doesn't have a --jsno option.\nDid you mean: --json\n"}, // an option of every command
		// The nearest wins: --arg is two from --app and one from --org.
		{[]string{"status", "--arg"}, "kx status doesn't have a --arg option.\nDid you mean: --org\n"},
		// Hidden options are never suggested.
		{[]string{"deploy", "--api-urll", "x"}, "kx deploy doesn't have a --api-urll option.\nSee examples: kx deploy --help\n"},
		{[]string{"status", "--nope"}, "kx status doesn't have a --nope option.\nSee examples: kx status --help\n"},
		{[]string{"token", "revoke", "x", "--yse"}, "kx token revoke doesn't have a --yse option.\nDid you mean: --yes\n"},

		// One dash: the parser names the first letter it doesn't know; the
		// rest of the word is what was meant.
		{[]string{"deploy", "-imgae", "nginx"}, "kx deploy doesn't have a -i option.\nDid you mean: --image\n"},
		{[]string{"deploy", "-image=nginx"}, "kx deploy doesn't have a -i option.\nDid you mean: --image\n"},
		{[]string{"deploy", "-app", "web"}, "kx deploy doesn't have a -a option.\nDid you mean: --app\n"},
		{[]string{"logs", "-since", "2h"}, "kx logs doesn't have a -s option.\nDid you mean: --since\n"},
		// A single unknown letter gets no guess.
		{[]string{"logs", "-x"}, "kx logs doesn't have a -x option.\nSee examples: kx logs --help\n"},
		{[]string{"logs", "-fx"}, "kx logs doesn't have a -x option.\nSee examples: kx logs --help\n"},
		{[]string{"logs", "-a"}, "kx logs doesn't have a -a option.\nSee examples: kx logs --help\n"},
		{[]string{"rollback", "-x"}, "kx rollback doesn't have a -x option.\nSee examples: kx rollback --help\n"},

		// The same in --json.
		{[]string{"deploy", "--imgae", "x", "--json"}, `{"error":{"code":"usage","message":"kx deploy doesn't have a --imgae option.","fix":"Did you mean: --image"}}` + "\n"},
		{[]string{"status", "--nope", "--json"}, `{"error":{"code":"usage","message":"kx status doesn't have a --nope option.","fix":"See examples: kx status --help"}}` + "\n"},
	})
}

// kx deploy's --repository and --tag, and kx login's --expires, are
// suggested like every other option.
func TestUnknownFlag_Suggests_TagsAndRepository(t *testing.T) {
	checkUsage(t, []usageCase{
		{[]string{"deploy", "--repositry", "shop"}, "kx deploy doesn't have a --repositry option.\nDid you mean: --repository\n"},
		{[]string{"deploy", "--repositry=shop"}, "kx deploy doesn't have a --repositry option.\nDid you mean: --repository\n"},
		{[]string{"deploy", "--repo", "shop"}, "kx deploy doesn't have a --repo option.\nDid you mean: --repository\n"},  // a prefix
		{[]string{"deploy", "-repository", "shop"}, "kx deploy doesn't have a -r option.\nDid you mean: --repository\n"}, // one dash
		{[]string{"deploy", "--tga", "1.4.0"}, "kx deploy doesn't have a --tga option.\nDid you mean: --tag\n"},
		{[]string{"deploy", "--tags", "1.4.0"}, "kx deploy doesn't have a --tags option.\nDid you mean: --tag\n"},
		{[]string{"login", "--expirs", "30d"}, "kx login doesn't have a --expirs option.\nDid you mean: --expires\n"},
		{[]string{"deploy", "--repositry", "shop", "--json"}, `{"error":{"code":"usage","message":"kx deploy doesn't have a --repositry option.","fix":"Did you mean: --repository"}}` + "\n"},
	})
}

// A mistake in how kx was called is explained before anything else, also on
// a terminal with no login, where a command that needs one would otherwise
// log in first.
func TestUsage_BeforeAutoLogin(t *testing.T) {
	for _, tc := range []usageCase{
		{[]string{"deploy", "--imgae", "nginx"}, "kx deploy doesn't have a --imgae option.\nDid you mean: --image\n"},
		{[]string{"status", "--jsno"}, "kx status doesn't have a --jsno option.\nDid you mean: --json\n"},
		{[]string{"logs", "-since", "2h"}, "kx logs doesn't have a -s option.\nDid you mean: --since\n"},
		{[]string{"apps", "lst"}, "kx apps has no command called \"lst\".\nDid you mean: kx apps list\n"},
		{[]string{"deplyo"}, "kx has no command called \"deplyo\".\nDid you mean: kx deploy\n"},
		{[]string{"rollback", "extra"}, "kx rollback takes no arguments.\nSee examples: kx rollback --help\n"},
		// A NAME=VALUE that took the place of an option's value (kx env set
		// --app $APP DB_URL=$DB_URL, with $APP empty).
		{[]string{"env", "set", "--app", dbURL, "LOG_LEVEL=debug"}, given("kx env set --app", "See examples: kx env set --help")},
		{[]string{"env", "unset", "--app", dbURL, "OLD_FLAG"}, given("kx env unset --app", "See examples: kx env unset --help")},
		{[]string{"env", "list", "--app", dbURL}, given("kx env list --app", "See examples: kx env list --help")},
		{[]string{"env", "--org", dbURL}, given("kx env --org", "See examples: kx env --help")},
		{[]string{"status", "--app", dbURL}, given("kx status --app", "See examples: kx status --help")},
		{[]string{"apps", "get", dbURL}, given("kx apps get", "See examples: kx apps get --help")},
	} {
		h := newHarness(t)
		h.link("shop-api", appShopID, "acme-corp")
		h.tty, h.password = true, tokCorp
		code := h.run(tc.args...)
		if code != 2 || h.err.String() != tc.want || h.out.String() != "" {
			t.Errorf("kx %s: exit %d\nstderr %q\nwant   %q\nstdout %q", strings.Join(tc.args, " "), code, h.err.String(), tc.want, h.out.String())
		}
		if len(h.opened) != 0 {
			t.Errorf("kx %s opened %v", strings.Join(tc.args, " "), h.opened)
		}
		if reqs := h.api.got(); len(reqs) != 0 {
			t.Errorf("kx %s asked Kubernetix %v", strings.Join(tc.args, " "), reqs)
		}
	}
}

// kx --version and kx -v print what kx version prints.
func TestVersionFlag(t *testing.T) {
	old := version.Version
	version.Version = "1.1.0"
	defer func() { version.Version = old }()
	h := newHarness(t)
	for _, json := range []bool{false, true} {
		cmd := []string{"version"}
		if json {
			cmd = append(cmd, "--json")
		}
		h.expect(h.run(cmd...), 0)
		want := h.out.String()
		if !strings.Contains(want, "1.1.0") {
			t.Fatalf("kx %v = %q", cmd, want)
		}
		for _, alias := range [][]string{{"--version"}, {"-v"}, {"--version", "--json"}, {"--json", "-v"}} {
			if hasJSONFlag(alias) != json {
				continue
			}
			h.expect(h.run(alias...), 0)
			if h.out.String() != want || h.err.String() != "" {
				t.Errorf("kx %v: stdout %q stderr %q, want %q", alias, h.out.String(), h.err.String(), want)
			}
		}
	}

	// Bare kx is still the quickstart.
	h.expect(h.run(), 0)
	if !strings.HasPrefix(h.out.String(), "kx puts the app in this folder on Kubernetix") {
		t.Fatalf("kx = %q", h.out.String())
	}
	// --version belongs to kx itself, and kx --help shows it.
	h.expect(h.run("--help"), 0)
	if !strings.Contains(h.out.String(), "-v, --version") {
		t.Fatalf("kx --help does not show --version:\n%s", h.out.String())
	}
	checkUsage(t, []usageCase{
		{[]string{"deploy", "--version"}, "kx deploy doesn't have a --version option.\nSee examples: kx deploy --help\n"},
		{[]string{"--versio"}, "kx doesn't have a --versio option.\nDid you mean: --version\n"},
		{[]string{"--version", "deplyo"}, "kx has no command called \"deplyo\".\nDid you mean: kx deploy\n"},
	})
}

// guardGroups reaches a group inside a group, keeps a group's own check of
// an empty command line, and lets a group without a run of its own answer
// a mistyped sub-command too.
func TestGuardGroups(t *testing.T) {
	root := &cobra.Command{Use: "kx", SilenceErrors: true, SilenceUsage: true}
	root.SuggestionsMinimumDistance = 2
	inner := &cobra.Command{Use: "inner"} // no Args, no Run
	inner.AddCommand(&cobra.Command{Use: "leaf", Run: func(*cobra.Command, []string) {}})
	outer := &cobra.Command{
		Use:  "outer",
		Args: func(*cobra.Command, []string) error { return errors.New("outer checked") },
		RunE: func(*cobra.Command, []string) error { return nil },
	}
	outer.AddCommand(inner)
	root.AddCommand(outer)
	guardGroups(root)
	run := func(args ...string) error {
		root.SetArgs(args)
		root.SetOut(io.Discard)
		root.SetErr(io.Discard)
		return root.Execute()
	}

	var u *kxerr.Usage
	if err := run("outer", "inner", "lef"); !errors.As(err, &u) || u.What != `kx outer inner has no command called "lef".` || u.Fix != "Did you mean: kx outer inner leaf" {
		t.Fatalf("kx outer inner lef: %v", err)
	}
	if err := run("outer"); err == nil || err.Error() != "outer checked" {
		t.Fatalf("kx outer: %v, want the group's own check", err)
	}
	if err := run("outer", "inner"); err != nil {
		t.Fatalf("kx outer inner: %v, want its help", err)
	}
}

func TestEditDistance(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want int
	}{
		{"", "abc", 3},
		{"abc", "", 3},
		{"kitten", "sitting", 3},
		{"flaw", "lawn", 2},
		{"IMAGE", "image", 0},
		{"buidl", "build", 2},
		{"imaxx", "image", 2},
		{"sincee", "since", 1},
	} {
		if got := editDistance(tc.a, tc.b); got != tc.want {
			t.Errorf("editDistance(%q, %q) = %d, want %d", tc.a, tc.b, got, tc.want)
		}
	}
}
