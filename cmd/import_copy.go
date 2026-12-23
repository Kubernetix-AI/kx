package cmd

import (
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"

	"github.com/kubernetix-ai/kx/internal/api"
)

// kx import's words: a sentence for each of the importer's codes (the WHY
// column), what a row creates, why a file can't be read, and the offer.
// The codes are the server's (codes.generated.json, a copy of which is in
// testdata/yaml-import; a test checks every code there has a sentence).
// A code kx doesn't know (a newer server) gets a sentence for its label
// followed by the code, so a server release never breaks kx.
//
// Params hold names, images, ports, sizes, counts and paths, never a value
// from the file; nothing here prints anything else.

// rowParams are a row's params.
type rowParams map[string]any

// s is a param as text: a string as it is, a whole number without a
// decimal point, "" for anything else.
func (p rowParams) s(key string) string {
	switch v := p[key].(type) {
	case string:
		return v
	case float64:
		if v == math.Trunc(v) && math.Abs(v) < 1e15 {
			return strconv.FormatInt(int64(v), 10)
		}
	}
	return ""
}

// n is a param as a whole number.
func (p rowParams) n(key string) (int, bool) {
	if v, ok := p[key].(float64); ok && v == math.Trunc(v) && math.Abs(v) < 1e9 {
		return int(v), true
	}
	if v, err := strconv.Atoi(p.s(key)); err == nil {
		return v, true
	}
	return 0, false
}

// or is s, or def when s is "".
func or(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

// titled is a plan or size id as people read it: "free" → "Free".
func titled(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// named is "Service web", or "Service" when the name isn't known.
func named(kind, name string) string {
	return strings.TrimSpace(kind + " " + name)
}

// list is a param list ("A,B,C") with its full count: "A, B, C and 2 more".
func list(names string, count int) string {
	var shown []string
	for _, n := range strings.Split(names, ",") {
		if n = strings.TrimSpace(n); n != "" {
			shown = append(shown, n)
		}
	}
	if more := count - len(shown); more > 0 {
		return strings.Join(shown, ", ") + fmt.Sprintf(" and %d more", more)
	}
	return joinAnd(shown)
}

// fileSize is what the file asks for: "512Mi memory, 0.5 CPU".
func fileSize(p rowParams) string {
	var parts []string
	if m := p.s("file_memory"); m != "" {
		parts = append(parts, m+" memory")
	}
	if c := p.s("file_cpu"); c != "" {
		parts = append(parts, c+" CPU")
	}
	return strings.Join(parts, ", ")
}

func probeName(probe string) string {
	switch probe {
	case "readiness":
		return "readinessProbe"
	case "liveness":
		return "livenessProbe"
	case "both":
		return "readinessProbe and livenessProbe"
	}
	return or(probe, "the health check")
}

// copyCtx is what a sentence may name besides the row: the workload the
// app comes from and the organization's plan.
type copyCtx struct {
	kind, name string
	plan       string
	// fullToken: the token is for the whole organization and has Configure,
	// the most a token can have, so a refusal to save secrets isn't for a
	// lack this token could fix (the server's one code doesn't say why).
	fullToken bool
}

// cantSaveWhy is why kx can't save secrets with this token, for a row.
func (c copyCtx) cantSaveWhy() string {
	if c.fullToken {
		return "Kubernetix didn't let this token save secrets"
	}
	return "this token can't save secrets"
}

func (c copyCtx) planName() string {
	if c.plan == "" {
		return "your plan"
	}
	return "your " + titled(c.plan) + " plan"
}

// envSecret is the shared start of a Secret value's sentence.
func envSecret(p rowParams) string {
	return "the value of " + or(p.s("env_var"), "a variable") + " in Secret " + p.s("secret")
}

// rowCopy is the WHY sentence of each code.
// ownCodes are kx's own row codes, for what this run's flags change
// (applyToRows) and a value kx couldn't read. The server never sends them.
var ownCodes = map[string]bool{
	envUnreadable: true, "object.secret_env_not_saved": true,
	"name.set": true, "image.set": true, "port.set": true, "size.set": true, "replicas.set": true,
	"command.set": true, "env.set": true,
	"secret.from_flag": true, "secret.left_empty": true, "input.left_empty": true,
}

var rowCopy = map[string]func(p rowParams, c copyCtx) string{
	// Name
	"name.imported":   func(p rowParams, c copyCtx) string { return "from " + named(c.kind, or(c.name, p.s("used"))) },
	"name.from_label": func(p rowParams, _ copyCtx) string { return "from the label " + p.s("label") },
	"name.changed_invalid": func(p rowParams, _ copyCtx) string {
		return "app names use lowercase letters, digits and hyphens, so kx uses " + p.s("used")
	},
	"name.changed_taken": func(p rowParams, _ copyCtx) string {
		return or(p.s("file_value"), "that name") + " is already an app here, so this one is " + p.s("used")
	},

	// Image
	"image.imported": func(rowParams, copyCtx) string { return "the container's image" },
	"image.no_tag":   func(rowParams, copyCtx) string { return "no version tag, so every deploy pulls :latest" },
	"image.credential": func(p rowParams, _ copyCtx) string {
		return "pulled with your saved credential " + p.s("credential") + " for " + p.s("host")
	},
	"image.invalid": func(p rowParams, _ copyCtx) string {
		if p.s("reason") == "missing" {
			return "the container has no image"
		}
		return "not an image name Kubernetix can use"
	},
	"image.other_containers": func(p rowParams, _ copyCtx) string {
		n, _ := p.n("count")
		return fmt.Sprintf("the pod has %d containers and an app runs one: kx used %s", max(n, 2), or(p.s("used"), "the main one"))
	},

	// Port
	"port.imported": func(p rowParams, _ copyCtx) string {
		if name := p.s("name"); name != "" {
			return "the container's port " + name
		}
		return "the container's port"
	},
	"port.several": func(p rowParams, _ copyCtx) string {
		n, _ := p.n("count")
		return fmt.Sprintf("the container lists %d ports and an app gets one: kx used %s", max(n, 2), p.s("used"))
	},
	"port.not_set": func(p rowParams, _ copyCtx) string {
		return "the file has no port, so Kubernetix checks the app on " + p.s("used")
	},
	"port.privileged": func(rowParams, copyCtx) string {
		return "apps don't run as root, so they can't listen below 1024: use 8080 or higher"
	},
	"port.not_http": func(p rowParams, _ copyCtx) string {
		return "only HTTP reaches apps, so port " + strings.TrimSpace(p.s("port")+" "+p.s("protocol")) + " can't be opened"
	},

	// Start command
	"command.imported": func(rowParams, copyCtx) string { return "the container's command and arguments" },
	"command.too_long": func(p rowParams, _ copyCtx) string {
		if p.s("field") == "args" {
			return "the arguments are longer than an app accepts"
		}
		return "the command is longer than an app accepts"
	},
	"command.working_dir": func(p rowParams, _ copyCtx) string {
		return "workingDir " + p.s("path") + " isn't available: set WORKDIR in your image"
	},

	// Size
	"size.imported": func(p rowParams, _ copyCtx) string {
		if f := fileSize(p); f != "" {
			return "the file asks for " + f
		}
		return "from the file"
	},
	"size.rounded": func(p rowParams, _ copyCtx) string {
		return "sizes come in steps: " + or(fileSize(p), "the file's size") + " rounds up to " + titled(p.s("used_size"))
	},
	"size.above_plan": func(p rowParams, c copyCtx) string {
		return "the file asks for " + or(fileSize(p), "more") + "; " + c.planName() + " runs " + titled(p.s("used_size"))
	},
	"size.above_largest": func(p rowParams, _ copyCtx) string {
		return "the file asks for " + or(fileSize(p), "more") + ", more than the largest size"
	},
	"size.not_set": func(rowParams, copyCtx) string { return "not set in the file, so your plan's first size" },
	"size.bad_quantity": func(rowParams, copyCtx) string {
		return "Kubernetix can't read the file's resources, so your plan's first size"
	},
	"size.gpu": func(p rowParams, _ copyCtx) string {
		return "GPUs aren't available (" + or(p.s("resource"), "gpu") + ")"
	},

	// Replicas
	"replicas.imported": func(rowParams, copyCtx) string { return "from the file" },
	"replicas.above_plan": func(p rowParams, c copyCtx) string {
		return "the file asks for " + p.s("wanted") + "; " + c.planName() + " runs up to " + or(p.s("max"), p.s("used"))
	},
	"replicas.zero":    func(rowParams, copyCtx) string { return "the file sets 0, and an app needs at least 1" },
	"replicas.invalid": func(rowParams, copyCtx) string { return "Kubernetix can't read the file's replica count" },
	"replicas.pod":     func(rowParams, copyCtx) string { return "a Pod becomes an app with 1 replica" },

	// Environment variables
	"env.imported": func(p rowParams, _ copyCtx) string {
		n, _ := p.n("count")
		return or(list(p.s("names"), n), "the file's variables")
	},
	"env.from_configmap": func(p rowParams, _ copyCtx) string {
		n, _ := p.n("count")
		s := list(p.s("names"), n) + " from ConfigMap " + p.s("configmap")
		if prefix := p.s("prefix"); prefix != "" {
			s += ", with the prefix " + prefix
		}
		return s
	},
	"env.configmap_missing": func(p rowParams, _ copyCtx) string {
		if name := p.s("name"); name != "" {
			return name + " comes from ConfigMap " + p.s("configmap") + ", which isn't in this file"
		}
		return "ConfigMap " + p.s("configmap") + " isn't in this file"
	},
	"env.optional_missing": func(p rowParams, _ copyCtx) string {
		return p.s("name") + " is optional, and " + named(or(p.s("kind"), "its source"), p.s("ref")) + " isn't in this file"
	},
	"env.placeholder": func(p rowParams, _ copyCtx) string {
		return or(p.s("name"), "a variable") + " has a placeholder, not a value"
	},
	"env.field_ref": func(p rowParams, _ copyCtx) string {
		return p.s("name") + " comes from the pod itself, which Kubernetix doesn't pass"
	},
	"env.invalid": func(p rowParams, _ copyCtx) string {
		name := or(p.s("name"), "a variable")
		switch p.s("reason") {
		case "name":
			return name + " isn't a name a variable can have"
		case "value_size", "total_size":
			return "the value of " + name + " is longer than apps allow"
		}
		return "Kubernetix can't use the value of " + name
	},
	// kx's own: a value the API hid from the token that kx couldn't read
	// from the file itself.
	envUnreadable: func(p rowParams, _ copyCtx) string {
		return "kx couldn't read the value of " + p.s("name") + " from the file"
	},

	// Secrets
	"secret.imported": func(p rowParams, _ copyCtx) string {
		return p.s("env_var") + " from Secret " + p.s("secret") + ", saved as a secret when you deploy"
	},
	"secret.renamed": func(p rowParams, _ copyCtx) string {
		return "saved as " + p.s("save_as") + " and given to the app as " + p.s("env_var")
	},
	"secret.missing": func(p rowParams, _ copyCtx) string {
		return p.s("env_var") + ": Secret " + p.s("secret") + " isn't in this file"
	},
	"secret.placeholder": func(p rowParams, _ copyCtx) string {
		return or(p.s("env_var"), "a secret") + " has a placeholder, not a value"
	},
	"secret.bad_base64": func(p rowParams, _ copyCtx) string { return envSecret(p) + " isn't valid base64" },
	"secret.not_text":   func(p rowParams, _ copyCtx) string { return envSecret(p) + " isn't text" },
	"secret.not_string": func(p rowParams, _ copyCtx) string { return envSecret(p) + " isn't a plain string" },
	"secret.empty":      func(p rowParams, _ copyCtx) string { return envSecret(p) + " is empty" },
	"secret.ambiguous": func(p rowParams, _ copyCtx) string {
		return "the file has more than one Secret named " + p.s("secret")
	},
	"secret.too_large": func(p rowParams, c copyCtx) string {
		if kb := p.s("max_kb"); kb != "" {
			return "the value of " + p.s("env_var") + " is over " + kb + " KB, the most " + c.planName() + " allows"
		}
		return "the value of " + p.s("env_var") + " is larger than " + c.planName() + " allows"
	},
	"secret.no_room": func(p rowParams, c copyCtx) string {
		room, _ := p.n("room")
		s := fmt.Sprintf("%s has room for %d more %s", c.planName(), room, plural2(room, "secret", "secrets"))
		if wanted, ok := p.n("wanted"); ok {
			s += fmt.Sprintf("; this file has %d", wanted)
		}
		return s
	},
	"secret.needs_admin":       func(rowParams, copyCtx) string { return "only an admin can save secrets" },
	"secret.token_cannot_save": func(_ rowParams, c copyCtx) string { return c.cantSaveWhy() },
	"secret.sops": func(p rowParams, _ copyCtx) string {
		return "the value of " + p.s("env_var") + " is encrypted with SOPS"
	},
	"secret.unreadable": func(p rowParams, _ copyCtx) string {
		return "kx couldn't read the value of " + p.s("env_var") + " from the file"
	},

	// Health check
	"health.imported": func(p rowParams, _ copyCtx) string {
		return "GET " + or(p.s("path"), "/") + ", from " + probeName(p.s("probe"))
	},
	"health.port_changed": func(p rowParams, _ copyCtx) string {
		return "checks run on the app's port " + p.s("used_port") + " (the file says " + p.s("file_port") + ")"
	},
	"health.not_http": func(p rowParams, _ copyCtx) string {
		return probeName(p.s("probe")) + " isn't HTTP, so Kubernetix checks GET / on " + p.s("used_port")
	},
	"health.plain_http": func(rowParams, copyCtx) string { return "checks use plain HTTP without headers" },
	"health.path_invalid": func(p rowParams, _ copyCtx) string {
		return "Kubernetix can't use the path of " + probeName(p.s("probe")) + ", so it checks GET /"
	},
	"health.timings_changed": func(p rowParams, _ copyCtx) string {
		return "some timings of " + probeName(p.s("probe")) + " are outside what apps allow"
	},
	"health.startup": func(rowParams, copyCtx) string { return "Kubernetix gives the app time to start" },
	"health.default": func(rowParams, copyCtx) string { return "no checks in the file, so Kubernetix checks GET /" },

	// Address
	"address.default": func(rowParams, copyCtx) string { return "the app gets its own HTTPS address" },
	"address.ingress_host": func(p rowParams, _ copyCtx) string {
		return p.s("host") + ": add it as a custom domain once the app runs"
	},

	// Everything else in the file
	"object.service": func(p rowParams, _ copyCtx) string {
		return named("Service", p.s("name")) + ": every Kubernetix app gets its own address"
	},
	"object.ingress": func(p rowParams, _ copyCtx) string {
		return named("Ingress", p.s("name")) + ": Kubernetix gives the app an HTTPS address"
	},
	"object.ingress_multi": func(p rowParams, _ copyCtx) string {
		return named("Ingress", p.s("name")) + ": one address can't lead to several apps"
	},
	"object.configmap_env": func(p rowParams, _ copyCtx) string {
		n, _ := p.n("count")
		return fmt.Sprintf("%s: %d %s as environment variables", named("ConfigMap", p.s("name")), n, plural2(n, "key", "keys"))
	},
	"object.secret_env": func(p rowParams, _ copyCtx) string {
		n, _ := p.n("count")
		return fmt.Sprintf("%s: %d %s, saved as %s when you deploy", named("Secret", p.s("name")), n,
			plural2(n, "key", "keys"), plural2(n, "a secret", "secrets"))
	},
	"object.secret_env_not_saved": func(p rowParams, c copyCtx) string {
		n, _ := p.n("count")
		why := c.cantSaveWhy()
		if p.s("why") == "secret.needs_admin" {
			why = "only an admin can save secrets"
		}
		return fmt.Sprintf("%s: %d %s, not saved: %s", named("Secret", p.s("name")), n, plural2(n, "key", "keys"), why)
	},

	// What this run's flags change (kx's own codes, never the server's)
	"name.set":     func(rowParams, copyCtx) string { return "you set it (--set name)" },
	"image.set":    func(rowParams, copyCtx) string { return "you set it (--set image)" },
	"port.set":     func(rowParams, copyCtx) string { return "you set it (--set port)" },
	"size.set":     func(rowParams, copyCtx) string { return "you set it (--set size)" },
	"replicas.set": func(rowParams, copyCtx) string { return "you set it (--set replicas)" },
	"command.set":  func(p rowParams, _ copyCtx) string { return "you set it (--set " + or(p.s("field"), "command") + ")" },
	"env.set":      func(p rowParams, _ copyCtx) string { return "you set it (--set env." + p.s("name") + ")" },
	"secret.from_flag": func(p rowParams, _ copyCtx) string {
		return "from $" + or(p.s("from"), p.s("save_as")) + " (--secret), saved as a secret when you deploy"
	},
	"secret.left_empty": func(p rowParams, _ copyCtx) string {
		return "secret " + p.s("name") + " left empty (--leave-empty): add it later"
	},
	"input.left_empty": func(p rowParams, _ copyCtx) string {
		return p.s("name") + " left empty (--leave-empty): add it later"
	},
	"object.mounted_files": func(p rowParams, _ copyCtx) string {
		return named(p.s("kind"), p.s("name")) + " is mounted as files at " + p.s("mount_path") + ": add those in the dashboard"
	},
	"object.mounted_placeholder": func(p rowParams, _ copyCtx) string {
		return "a placeholder is mounted at " + p.s("mount_path") + ": add the file in the dashboard"
	},
	"object.unused": func(p rowParams, _ copyCtx) string {
		return named(p.s("kind"), p.s("name")) + ": not used by " + or(p.s("app"), "this app")
	},
	"object.tls_secret": func(p rowParams, _ copyCtx) string {
		return named("Secret", p.s("name")) + ": Kubernetix provides HTTPS certificates"
	},
	"object.registry_secret": func(p rowParams, _ copyCtx) string {
		return named("Secret", p.s("name")) + ": registry logins are saved once per registry"
	},
	"object.sealed_secret": func(p rowParams, _ copyCtx) string {
		return named(p.s("kind"), p.s("name")) + ": only your cluster's controller can open it"
	},
	"object.disk": func(p rowParams, _ copyCtx) string {
		return named(p.s("kind"), p.s("name")) + ": apps don't have disks"
	},
	"object.hpa": func(p rowParams, _ copyCtx) string {
		return named("HorizontalPodAutoscaler", p.s("name")) + ": turn on autoscaling in the dashboard"
	},
	"object.keda": func(p rowParams, _ copyCtx) string {
		return named("ScaledObject", p.s("name")) + ": event-driven scaling isn't available yet"
	},
	"object.rollout_strategy": func(p rowParams, _ copyCtx) string {
		return "the " + or(p.s("strategy"), "rollout") + " strategy: Kubernetix deploys with rolling updates unless you choose otherwise"
	},
	"object.analysis_template": func(p rowParams, _ copyCtx) string {
		return named("AnalysisTemplate", p.s("name")) + ": Kubernetix runs its own checks"
	},
	"object.namespace": func(p rowParams, _ copyCtx) string {
		return named("Namespace", p.s("name")) + ": the app runs in your organization's own namespace"
	},
	"object.rbac": func(p rowParams, _ copyCtx) string {
		return named(p.s("kind"), p.s("name")) + ": apps don't get the Kubernetes API"
	},
	"object.network_policy": func(p rowParams, _ copyCtx) string {
		return named("NetworkPolicy", p.s("name")) + ": organizations are already cut off from each other"
	},
	"object.platform_managed": func(p rowParams, _ copyCtx) string {
		return named(p.s("kind"), p.s("name")) + ": Kubernetix manages this"
	},
	"object.certificates": func(p rowParams, _ copyCtx) string {
		return named(p.s("kind"), p.s("name")) + ": Kubernetix provides HTTPS certificates"
	},
	"object.monitoring": func(p rowParams, _ copyCtx) string {
		return named(p.s("kind"), p.s("name")) + ": Kubernetix collects the app's metrics itself"
	},
	"object.crd": func(p rowParams, _ copyCtx) string {
		return named("CustomResourceDefinition", p.s("name")) + ": apps can't add kinds of object"
	},
	"object.custom": func(p rowParams, _ copyCtx) string {
		return named(or(p.s("kind"), "This object"), p.s("name")) + " needs its own operator, which apps can't install"
	},
	"object.not_object": func(rowParams, copyCtx) string { return "this part of the file isn't a Kubernetes object" },
	"volume.empty_dir": func(p rowParams, _ copyCtx) string {
		return named("volume", p.s("name")) + ": write under /tmp instead, which is also emptied on restart"
	},
	"volume.host_path": func(p rowParams, _ copyCtx) string {
		return named("volume", p.s("name")) + ": apps can't read the machine's disk"
	},

	// Workloads
	"workload.pod": func(p rowParams, _ copyCtx) string {
		return named("Pod", p.s("name")) + " becomes an app with 1 replica"
	},
	"workload.replicaset": func(p rowParams, _ copyCtx) string {
		return named("ReplicaSet", p.s("name")) + ": imported like a Deployment"
	},
	"workload.statefulset": func(p rowParams, _ copyCtx) string {
		return named("StatefulSet", p.s("name")) + ": StatefulSets aren't supported"
	},
	"workload.daemonset": func(p rowParams, _ copyCtx) string {
		return named("DaemonSet", p.s("name")) + ": apps run where Kubernetix places them"
	},
	"workload.job": func(p rowParams, _ copyCtx) string {
		return named("Job", p.s("name")) + ": one-off tasks aren't supported yet"
	},
	"workload.cronjob": func(p rowParams, _ copyCtx) string {
		return named("CronJob", p.s("name")) + ": scheduled tasks aren't supported yet"
	},
	"workload.other": func(p rowParams, _ copyCtx) string { return named(p.s("kind"), p.s("name")) + ": one app at a time" },

	// Pod settings
	"pod.privileged": func(p rowParams, _ copyCtx) string {
		return or(p.s("setting"), "this setting") + ": apps never get root or extra permissions"
	},
	"pod.host_access": func(p rowParams, _ copyCtx) string {
		return or(p.s("setting"), "this setting") + ": apps can't use the machine's network or processes"
	},
	"pod.other_user": func(p rowParams, _ copyCtx) string {
		return "apps run as user 65534, not " + or(p.s("user"), "the file's user")
	},
	"pod.init_containers": func(p rowParams, _ copyCtx) string {
		n, _ := p.n("count")
		return "init containers don't run: " + list(p.s("names"), n)
	},
	"pod.pull_secrets": func(rowParams, copyCtx) string {
		return "Kubernetix uses the credential saved for the image's registry"
	},
	"pod.placement": func(p rowParams, _ copyCtx) string {
		return "Kubernetix places apps itself: " + list(p.s("settings"), 0)
	},
	"pod.managed_settings": func(p rowParams, _ copyCtx) string {
		n, _ := p.n("count")
		return "settings Kubernetix manages: " + list(p.s("settings"), n)
	},
	"pod.bookkeeping": func(rowParams, copyCtx) string { return "cluster bookkeeping from kubectl get" },
	"pod.unknown_field": func(p rowParams, _ copyCtx) string {
		return or(p.s("field"), "this setting") + " isn't a setting Kubernetix uses"
	},

	// A row about the file
	"read.too_many_apps": func(p rowParams, _ copyCtx) string {
		return "the file has " + p.s("count") + " apps; kx lists the first " + p.s("shown")
	},
}

// envUnreadable is kx's own code for a variable whose value the API hid
// from the token and kx couldn't read from the file: it needs input.
const envUnreadable = "env.unreadable"

// labelWords are the server's labels as the table shows them.
var labelWords = map[string]string{
	"imported":         "imported",
	"changed":          "changed",
	"needs_input":      "needs input",
	"not_used":         "not used",
	"not_supported":    "not supported",
	"not_imported_now": "not imported",
}

// labelFallback is the sentence of a code kx doesn't know, by label.
var labelFallback = map[string]string{
	"imported":         "copied from the file",
	"changed":          "changed to fit Kubernetix",
	"needs_input":      "needs a value from you",
	"not_used":         "Kubernetix doesn't need this",
	"not_supported":    "Kubernetix can't run this",
	"not_imported_now": "one app at a time",
}

var codeRe = regexp.MustCompile(`^[a-z0-9_]+(\.[a-z0-9_]+)*$`)

// safeCode is a code to print: the server's codes are lowercase words and
// dots; anything else is "unknown".
func safeCode(code string) string {
	if len(code) > 64 || !codeRe.MatchString(code) {
		return "unknown"
	}
	return code
}

// rowWhy is the WHY column of r.
func rowWhy(r api.ImportRow, c copyCtx) string {
	if f, ok := rowCopy[r.Code]; ok {
		return f(rowParams(r.Params), c)
	}
	return or(labelFallback[r.Label], "Kubernetix says") + " (" + safeCode(r.Code) + ")"
}

// rowLabel is the LABEL column of r.
func rowLabel(r api.ImportRow) string {
	if w, ok := labelWords[r.Label]; ok {
		return w
	}
	return or(safeCode(r.Label), "-")
}

// rowLine is the LINE column of r: its line, or the first of its lines.
func rowLine(r api.ImportRow) int {
	if r.Line > 0 {
		return r.Line
	}
	for _, l := range r.Lines {
		if l > 0 {
			return l
		}
	}
	return 0
}

// rowCreates is the WHAT WE CREATE column of r: what part of the new app
// it is, or "-" for a row that creates nothing.
func rowCreates(r api.ImportRow, appName string) string {
	switch r.Label {
	case "imported", "changed", "needs_input":
	default:
		return "-"
	}
	p := rowParams(r.Params)
	code := r.Code
	switch {
	case strings.HasPrefix(code, "name."):
		return "app " + or(p.s("used"), appName)
	case code == "size.gpu":
		return "-"
	case strings.HasPrefix(code, "size."):
		return "size " + p.s("used_size")
	case strings.HasPrefix(code, "replicas."):
		return "replicas " + p.s("used")
	case code == "port.imported", code == "port.privileged", code == "port.set":
		return "port " + p.s("port")
	case code == "port.not_set", code == "port.several":
		return "port " + p.s("used")
	case code == "env.imported", code == "env.from_configmap":
		n, _ := p.n("count")
		return fmt.Sprintf("env %d %s", n, plural2(n, "variable", "variables"))
	case strings.HasPrefix(code, "env."):
		return "env " + p.s("name")
	case strings.HasPrefix(code, "secret."):
		return "secret " + or(p.s("save_as"), p.s("env_var"))
	case strings.HasPrefix(code, "health."):
		return "health check"
	case code == "image.imported", code == "image.no_tag", code == "image.set":
		return "image " + p.s("image")
	case code == "image.invalid":
		return "image"
	case strings.HasPrefix(code, "command."):
		return or(p.s("field"), "command")
	case code == "address.default":
		return "address"
	}
	return "-"
}

// readProblem says why the file can't be read, by the server's read.*
// code (or the same code from kx's own checks): what happened and the fix.
func readProblem(e api.ImportReadError, limit int) (what, fix string) {
	p := rowParams(e.Params)
	line := ""
	if e.Line > 0 {
		line = "Line " + strconv.Itoa(e.Line)
	}
	smaller := "Import just the Deployment you want to run, with its Service, ConfigMaps and Secrets."
	switch e.Code {
	case "read.too_large":
		if l, ok := p.n("limit"); ok && l > 0 {
			limit = l
		}
		return fmt.Sprintf("This file is larger than %d KB, the most the importer reads.", max(limit/1024, 1)), smaller
	case "read.archive":
		return "This file is an archive, maybe a Helm chart, and kx imports YAML.", "Turn it into YAML first: helm template my-app ./chart.tgz > app.yaml"
	case "read.not_text":
		return "This file isn't UTF-8 text.", "Save it as UTF-8, then run kx import again."
	case "read.yaml_indent":
		return or(line, "A line") + " of this file is indented differently from the lines around it.", "Fix its indentation, then run kx import again."
	case "read.yaml_tab":
		return or(line, "A line") + " of this file starts with a tab, and YAML needs spaces.", "Indent it with spaces, then run kx import again."
	case "read.yaml_duplicate_key":
		key := p.s("key")
		if key == "" || mayBeSecret(key) {
			key = "a key"
		}
		return or(line, "A line") + " of this file repeats " + key + " in the same block.", "Keep one of them, then run kx import again."
	case "read.yaml_syntax":
		if line != "" {
			return "Kubernetix can't read line " + strconv.Itoa(e.Line) + " of this file.", "Check its indentation, and that each key ends with a colon."
		}
		return "Kubernetix can't read this file.", "Check its indentation, and that each key ends with a colon."
	case "read.too_complex":
		return "This file is too large for the importer to read.", smaller
	case "read.helm":
		return "This is a Helm template, with placeholders that Helm fills in.", "Render it first, then import the result: helm template my-app ./chart > app.yaml"
	case "read.compose":
		return "This is a Docker Compose file, and kx imports Kubernetes files.", "Deploy each service's image as its own app: kx deploy --app NAME --image IMAGE"
	case "read.workflow":
		return "This is a GitHub Actions workflow, not a Kubernetes file.", "Import the Kubernetes file it deploys, or deploy from GitHub with kx deploy --github."
	case "read.kustomize":
		return "This is a kustomization file.", "Build it first, then import the result: kubectl kustomize ./ > app.yaml"
	case "read.sops":
		return "Some values in this file are encrypted with SOPS.", "Decrypt the file first, then run kx import again."
	case "read.not_kubernetes":
		return "This file has no Kubernetes object: each one needs an apiVersion and a kind.", "Import a Deployment, for example: kubectl get deployment web -o yaml > web.yaml"
	}
	return "Kubernetix can't read this file (" + safeCode(e.Code) + ").", "Check the file, then run kx import again."
}

// triggerWhat is how the offer's first line names each trigger.
var triggerWhat = map[string]string{
	"disk":            "a disk",
	"statefulset":     "a StatefulSet",
	"daemonset":       "a DaemonSet",
	"job":             "a Job",
	"cronjob":         "a CronJob",
	"helm":            "Helm placeholders",
	"compose":         "Docker Compose services",
	"operator":        "a custom resource that needs an operator",
	"init_containers": "init containers",
	"sidecar":         "a second container in a pod",
}

// triggerName is the row code whose name param the offer names a
// trigger's object by.
var triggerName = map[string]string{
	"disk":        "object.disk",
	"statefulset": "workload.statefulset",
	"daemonset":   "workload.daemonset",
	"job":         "workload.job",
	"cronjob":     "workload.cronjob",
	"operator":    "object.crd",
}

// offerLines are the lines of the offer: what the importer didn't bring
// in, then what Business and Enterprise include. rows are the chosen app's
// (none when the file has no app); plan is the organization's.
func offerLines(triggers []string, rows []api.ImportRow, plan, bookCall, plansURL string) []string {
	if len(triggers) == 0 {
		return nil
	}
	var lines []string
	var first []string
	var others []string
	for _, r := range rows {
		if r.Code == "workload.other" {
			if n := rowParams(r.Params).s("name"); n != "" {
				others = append(others, n)
			}
		}
	}
	var also []string
	for _, t := range triggers {
		if t == "several_workloads" {
			if len(others) > 0 {
				first = append(first, "Not imported: "+strings.Join(others, ", ")+" (one app at a time).")
			} else {
				first = append(first, "Not imported: the file's other apps (one app at a time).")
			}
			continue
		}
		what, ok := triggerWhat[t]
		if !ok {
			continue
		}
		var names []string
		for _, r := range rows {
			if r.Code == triggerName[t] {
				if n := rowParams(r.Params).s("name"); n != "" {
					names = append(names, n)
				}
			}
		}
		if len(names) > 0 {
			what += " (" + strings.Join(names, ", ") + ")"
		}
		also = append(also, what)
	}
	if len(also) > 0 {
		first = append(first, "Also in this file: "+joinAnd(also)+".")
	}
	if len(first) > 0 {
		lines = append(lines, strings.Join(first, " "))
	}
	switch plan {
	case "business", "enterprise":
		line := "Your plan includes it: we personally migrate your services for you."
		if bookCall != "" {
			line += " Book a call to plan the move: " + bookCall
		}
		return append(lines, line)
	}
	lines = append(lines, "On Business and Enterprise we personally migrate your services for you.")
	if bookCall != "" {
		lines = append(lines, "  Book a call:          "+bookCall)
	}
	return append(lines, "  Upgrade to Business:  "+plansURL)
}
