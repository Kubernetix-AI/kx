package cmd

import (
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/kubernetix-ai/kx/internal/config"
	"github.com/kubernetix-ai/kx/internal/kxerr"
)

// Command groups, in the order --help shows them: what most people need,
// then the rest.
const (
	groupStart = "start"
	groupMore  = "more"
)

// registry holds every command constructor; each command file adds its
// own from init.
var registry []func(*App) *cobra.Command

// register adds a command to kx. Call it from an init function in the
// command's own file:
//
//	func init() { register(newDeployCmd) }
func register(newCmd func(*App) *cobra.Command) { registry = append(registry, newCmd) }

const helpTemplate = `{{with (or .Long .Short)}}{{.}}

{{end}}{{if .HasExample}}Examples:
{{.Example}}

{{end}}Usage:{{if .Runnable}}
  {{.UseLine}}{{end}}{{if .HasAvailableSubCommands}}
  {{.CommandPath}} <command>{{end}}{{if gt (len .Aliases) 0}}

Also called:
  {{.NameAndAliases}}{{end}}{{if .HasAvailableSubCommands}}{{$cmds := .Commands}}{{if eq (len .Groups) 0}}

Commands:{{range $cmds}}{{if .IsAvailableCommand}}
  {{rpad .Name .NamePadding }} {{.Short}}{{end}}{{end}}{{else}}{{range $group := .Groups}}

{{.Title}}{{range $cmds}}{{if (and (eq .GroupID $group.ID) .IsAvailableCommand)}}
  {{rpad .Name .NamePadding }} {{.Short}}{{end}}{{end}}{{end}}{{end}}{{end}}{{if .HasAvailableLocalFlags}}

Options:
{{.LocalFlags.FlagUsages | trimTrailingWhitespaces}}{{end}}{{if .HasAvailableInheritedFlags}}

Options for every command:
{{.InheritedFlags.FlagUsages | trimTrailingWhitespaces}}{{end}}{{if .HasAvailableSubCommands}}

More about a command: {{.CommandPath}} <command> --help{{end}}
`

func newRoot(a *App) *cobra.Command {
	var showVersion bool
	root := &cobra.Command{
		Use:   "kx",
		Short: "kx puts the app in this folder on Kubernetix.",
		Example: `  kx deploy                build this folder and put it live (logs in first if needed)
  kx status                see what's live
  kx logs --follow         watch your app's output
  kx open                  open your app in the browser`,
		Args:          cobra.ArbitraryArgs,
		SilenceErrors: true,
		SilenceUsage:  true,
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) > 0 {
				return unknownCommand(cmd, args[0])
			}
			if showVersion {
				return printVersion(a)
			}
			return quickstart(a, cmd)
		},
	}
	root.CompletionOptions.HiddenDefaultCmd = true
	root.SuggestionsMinimumDistance = 2
	cobra.EnableCommandSorting = false
	root.SetHelpTemplate(helpTemplate)
	root.SetFlagErrorFunc(func(c *cobra.Command, err error) error { return flagError(c, err) })

	pf := root.PersistentFlags()
	pf.BoolVar(&a.jsonOut, "json", false, "print machine-readable JSON")
	pf.StringVar(&a.orgFlag, "org", "", "use this `org` (default: the folder's, then your last login)")
	pf.StringVar(&a.apiURL, "api-url", "", "the Kubernetix API `address`")
	_ = pf.MarkHidden("api-url")
	root.Flags().BoolVarP(&showVersion, "version", "v", false, "show which kx this is, like kx version")

	root.AddGroup(
		&cobra.Group{ID: groupStart, Title: "Get started:"},
		&cobra.Group{ID: groupMore, Title: "More commands:"},
	)
	cmds := make([]*cobra.Command, 0, len(registry))
	for _, newCmd := range registry {
		c := newCmd(a)
		c.SilenceErrors, c.SilenceUsage = true, true
		cmds = append(cmds, c)
	}
	sort.SliceStable(cmds, func(i, j int) bool { return commandRank(cmds[i].Name()) < commandRank(cmds[j].Name()) })
	root.AddCommand(cmds...)

	// kx help <command> keeps working, but --help is what kx advertises.
	// Cobra only adds its help command to a command that has subcommands,
	// so this comes after AddCommand.
	root.InitDefaultHelpCmd()
	for _, c := range root.Commands() {
		if c.Name() == "help" {
			c.Hidden = true
		}
	}
	// Cobra adds kx completion (hidden) only when kx runs; adding it now
	// lets guardGroups reach it too.
	root.InitDefaultCompletionCmd()
	guardGroups(root)
	return root
}

// guardGroups makes every command group under c (kx token, kx apps, ...)
// answer a mistyped sub-command the way kx answers a mistyped command,
// instead of saying the group takes no arguments. A group run on its own
// does what it did before.
func guardGroups(c *cobra.Command) {
	for _, g := range c.Commands() {
		if !g.HasSubCommands() {
			continue
		}
		g.SuggestionsMinimumDistance = c.Root().SuggestionsMinimumDistance
		check := g.Args
		g.Args = func(cmd *cobra.Command, args []string) error {
			if len(args) > 0 {
				return unknownCommand(cmd, args[0])
			}
			if check == nil {
				return nil
			}
			return check(cmd, args)
		}
		// Cobra shows the help of a group it can't run without checking
		// its arguments, so give such a group (kx completion) a run that
		// shows the same help.
		if g.Run == nil && g.RunE == nil {
			g.RunE = func(cmd *cobra.Command, _ []string) error { return cmd.Help() }
		}
		guardGroups(g)
	}
}

// commandOrder is the order --help lists commands in (the order people
// need them); commands not listed follow alphabetically.
var commandOrder = []string{"deploy", "github", "status", "logs", "rollback", "open", "apps", "env", "scale", "link", "login", "logout", "token", "whoami", "version"}

func commandRank(name string) string {
	for i, n := range commandOrder {
		if n == name {
			return fmt.Sprintf("%03d", i)
		}
	}
	return "999" + name
}

func quickstart(a *App, cmd *cobra.Command) error {
	r, err := config.Resolve(config.Flags{Dir: a.Dir}, a.Getenv)
	if err != nil {
		return err
	}
	var orgs []string
	if r.User != nil {
		orgs = r.User.OrgNames()
	}
	p := a.printer()
	if a.jsonOut {
		return p.PrintJSON(struct {
			Steps    []string `json:"steps"`
			LoggedIn []string `json:"logged_in"`
		}{[]string{"kx deploy"}, append([]string{}, orgs...)})
	}
	deploy := "log in, then build this folder and put it live"
	if len(orgs) > 0 {
		deploy = "build this folder and put it live (✓ logged in to " + joinAnd(orgs) + ")"
	}
	p.Result(strings.Join([]string{
		"kx puts the app in this folder on Kubernetix, in two steps:",
		"",
		"  1. Install kx    ✓ done",
		"  2. kx deploy     " + deploy,
		"",
		"Then: kx status, kx logs, kx open. Every command: kx --help",
	}, "\n"))
	return nil
}

// sensitiveArgs, in a command group's Annotations, says its arguments may hold
// a secret (kx env: a value typed without kx env set). A mistyped
// sub-command there is repeated only when it's close to one of the group's,
// and an option's value there, or an option kx can't read, never is.
const sensitiveArgs = "kx:sensitive-args"

// sensitive reports whether c is, or is under, a group with sensitiveArgs.
func sensitive(c *cobra.Command) bool {
	for ; c != nil; c = c.Parent() {
		if c.Annotations[sensitiveArgs] != "" {
			return true
		}
	}
	return false
}

// unknownCommand explains a command that cmd (kx itself, or a group such as
// kx token) doesn't have, suggesting the closest one it has. It never
// repeats a word with "=" in it (NAME=VALUE), nor, in a group with
// sensitiveArgs, a word that isn't close to a command: either may be a secret.
func unknownCommand(cmd *cobra.Command, name string) error {
	path := cmd.CommandPath()
	what := fmt.Sprintf("%s has no command called %q.", path, name)
	// Cobra offers every command close enough, in alphabetical order;
	// suggest the nearest, as for options (kx env unst: unset, not list).
	s := cmd.SuggestionsFor(name)
	sort.SliceStable(s, func(i, j int) bool { return editDistance(name, s[i]) < editDistance(name, s[j]) })
	if strings.Contains(name, "=") || (len(s) == 0 && sensitive(cmd)) {
		what = path + " has no command called that (kx doesn't show it: it may be a secret)."
	}
	if len(s) > 0 {
		return &kxerr.Usage{What: what, Fix: "Did you mean: " + path + " " + s[0]}
	}
	if !cmd.HasParent() {
		return &kxerr.Usage{What: what, Fix: "See every command: kx --help"}
	}
	var names []string
	for _, c := range cmd.Commands() {
		if c.IsAvailableCommand() {
			names = append(names, c.Name())
		}
	}
	return &kxerr.Usage{What: what, Fix: "Commands: " + strings.Join(names, ", ") + ". See examples: " + path + " --help"}
}

var (
	invalidFlagValueRe = regexp.MustCompile(`^invalid argument ("(?:[^"\\]|\\.)*") for "(?:-(\w), )?--([\w-]+)" flag: `)
	shorthandNeedsRe   = regexp.MustCompile(`^flag needs an argument: '(\w)' in -`)
)

// flagError rewrites the flag parser's messages (which can carry Go parse
// errors) as kx's two lines.
func flagError(c *cobra.Command, err error) error {
	msg := err.Error()
	path := c.CommandPath()
	what := strings.TrimSuffix(msg, ".") + "."
	typed := "" // an unknown option's name, to suggest the closest one
	if name, ok := strings.CutPrefix(msg, "unknown flag: "); ok {
		what = fmt.Sprintf("%s doesn't have a %s option.", path, name)
		typed = strings.TrimPrefix(name, "--")
	} else if name, ok := strings.CutPrefix(msg, "unknown shorthand flag: "); ok {
		what = fmt.Sprintf("%s doesn't have a -%s option.", path, strings.SplitN(strings.Trim(name, "'"), "'", 2)[0])
		// "'i' in -imgae": a word from the unknown letter on is usually a
		// long option typed with one dash.
		if _, word, ok := strings.Cut(name, " in -"); ok {
			if word, _, _ = strings.Cut(word, "="); len(word) > 1 {
				typed = word
			}
		}
	} else if m := invalidFlagValueRe.FindStringSubmatch(msg); m != nil {
		// An on/off option's value is never repeated, on any command: it can
		// be a secret (kx env set --stdin=<value>). Nor is any value on a
		// command with sensitiveArgs.
		switch f := c.Flags().Lookup(m[3]); {
		case f != nil && f.Value.Type() == "bool":
			what = fmt.Sprintf("%s --%s doesn't take a value (kx doesn't show it: it may be a secret).", path, m[3])
		case sensitive(c):
			what = fmt.Sprintf("%s --%s doesn't take that value (kx doesn't show it: it may be a secret).", path, m[3])
		default:
			what = fmt.Sprintf("%s --%s doesn't take %s.", path, m[3], m[1])
		}
	} else if strings.HasPrefix(msg, "bad flag syntax: ") && sensitive(c) {
		// The parser repeats the whole argument (--=<value>).
		what = path + " can't read one of its options (kx doesn't show it: it may be a secret)."
	} else if name, ok := strings.CutPrefix(msg, "flag needs an argument: --"); ok {
		what = fmt.Sprintf("%s --%s needs a value.", path, name)
	} else if m := shorthandNeedsRe.FindStringSubmatch(msg); m != nil {
		name := "-" + m[1]
		if f := c.Flags().ShorthandLookup(m[1]); f != nil {
			name = "--" + f.Name
		}
		what = fmt.Sprintf("%s %s needs a value.", path, name)
	}
	if f := closestFlag(c, typed); f != "" {
		return &kxerr.Usage{What: what, Fix: "Did you mean: --" + f}
	}
	return &kxerr.Usage{What: what, Fix: "See examples: " + path + " --help"}
}

// closestFlag returns the name of c's visible option nearest to typed, by
// the rule kx suggests commands with (at most SuggestionsMinimumDistance
// letters different, ignoring case, or the start of the name), or "" when
// none is that close.
func closestFlag(c *cobra.Command, typed string) string {
	if typed == "" {
		return ""
	}
	limit := c.Root().SuggestionsMinimumDistance
	best, bestDist := "", 0
	c.Flags().VisitAll(func(f *pflag.Flag) {
		if f.Hidden {
			return
		}
		d := editDistance(typed, f.Name)
		if d > limit && !strings.HasPrefix(strings.ToLower(f.Name), strings.ToLower(typed)) {
			return
		}
		if best == "" || d < bestDist {
			best, bestDist = f.Name, d
		}
	})
	return best
}

// editDistance is the Levenshtein distance between a and b, ignoring case:
// the measure cobra suggests commands by.
func editDistance(a, b string) int {
	a, b = strings.ToLower(a), strings.ToLower(b)
	prev := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur := make([]int, len(b)+1)
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev = cur
	}
	return prev[len(b)]
}

// usageArgs returns a cobra.PositionalArgs that allows min..max arguments
// and explains a mismatch in two lines.
func usageArgs(min, max int, use string) cobra.PositionalArgs {
	return func(c *cobra.Command, args []string) error {
		if len(args) >= min && len(args) <= max {
			return nil
		}
		what := c.CommandPath() + " takes no arguments."
		switch {
		case max > 0 && len(args) > max:
			what = fmt.Sprintf("%s takes at most %d argument%s.", c.CommandPath(), max, plural(max))
		case len(args) < min:
			what = fmt.Sprintf("%s needs %s.", c.CommandPath(), use)
		}
		return &kxerr.Usage{What: what, Fix: "See examples: " + c.CommandPath() + " --help"}
	}
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

func joinAnd(items []string) string {
	switch len(items) {
	case 0:
		return ""
	case 1:
		return items[0]
	}
	return strings.Join(items[:len(items)-1], ", ") + " and " + items[len(items)-1]
}
