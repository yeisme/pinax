package cli

import (
	"strings"
	"sync"

	"github.com/spf13/cobra"
	"github.com/yeisme/pinax/pkg/pinaxclient"
)

// remoteFlagKind selects how a cobra flag value is converted into an RPC param.
type remoteFlagKind int

const (
	remoteFlagString remoteFlagKind = iota
	remoteFlagBool
	remoteFlagInt
	remoteFlagStringArray
	remoteFlagCSV
)

// remoteParamSpec maps one cobra flag onto one RPC param key.
type remoteParamSpec struct {
	Key          string
	Flag         string
	Kind         remoteFlagKind
	FallbackFlag string // used when Flag is empty (see note list --group)
}

// remoteCommandSpec describes how one CLI command path maps onto one RPC
// method. ArgParams maps positional arguments to param keys (its length is the
// command's arity); Const carries fixed params; Flags maps cobra flags.
type remoteCommandSpec struct {
	CommandPath string
	Method      string
	ArgParams   []string
	Const       map[string]string
	Flags       []remoteParamSpec
}

// remoteCommandRegistry is the single source of truth for remote-dispatchable
// commands, lazily initialized on first remote dispatch or catalog inspection.
var remoteCommandRegistry = sync.OnceValue(func() map[string]remoteCommandSpec {
	noteRead := remoteCommandSpec{
		Method:    "Pinax.Note.Read",
		ArgParams: []string{"ref"},
		Flags:     []remoteParamSpec{s("display", "display")},
	}
	notePreview := noteRead
	notePreview.Flags = nil
	monitorFlags := []remoteParamSpec{
		s("command", "command"), s("query", "query"), s("status", "status"),
		s("since", "since"), s("until", "until"), i("limit", "limit"),
	}
	return map[string]remoteCommandSpec{
		"activity list": {
			CommandPath: "activity list", Method: "Pinax.Workbench.Activity.List",
			Flags: []remoteParamSpec{s("source", "source"), s("query", "query"), s("status", "status"), s("object", "object"), s("since", "since"), s("until", "until"), i("limit", "limit")},
		},
		"activity show":             {CommandPath: "activity show", Method: "Pinax.Workbench.Activity.Show", ArgParams: []string{"event_id"}},
		"api manifest":              {CommandPath: "api manifest", Method: "Pinax.Transport.Manifest"},
		"database view render":      {CommandPath: "database view render", Method: "Pinax.DatabaseView.Render", ArgParams: []string{"name"}},
		"draft list":                {CommandPath: "draft list", Method: "Pinax.Draft.List"},
		"draft show":                {CommandPath: "draft show", Method: "Pinax.Draft.Show", ArgParams: []string{"ref"}, Flags: []remoteParamSpec{s("display", "display")}},
		"draft create":              {CommandPath: "draft create", Method: "Pinax.Draft.Create", ArgParams: []string{"title"}, Flags: []remoteParamSpec{s("body", "body"), b("dry_run", "dry-run"), b("yes", "yes")}},
		"draft promote":             {CommandPath: "draft promote", Method: "Pinax.Draft.Promote", ArgParams: []string{"ref"}, Flags: []remoteParamSpec{s("status", "status"), s("folder", "folder"), s("kind", "kind"), b("dry_run", "dry-run"), b("yes", "yes")}},
		"draft archive":             {CommandPath: "draft archive", Method: "Pinax.Draft.Archive", ArgParams: []string{"ref"}, Flags: []remoteParamSpec{b("dry_run", "dry-run"), b("yes", "yes")}},
		"draft discard":             {CommandPath: "draft discard", Method: "Pinax.Draft.Discard", ArgParams: []string{"ref"}, Flags: []remoteParamSpec{b("dry_run", "dry-run"), b("yes", "yes")}},
		"folder list":               {CommandPath: "folder list", Method: "Pinax.Folder.List", Flags: []remoteParamSpec{s("purpose", "purpose"), s("under", "under"), b("include_empty", "include-empty"), i("depth", "depth")}},
		"folder show":               {CommandPath: "folder show", Method: "Pinax.Folder.Show", ArgParams: []string{"path"}},
		"folder create":             {CommandPath: "folder create", Method: "Pinax.Folder.Create", ArgParams: []string{"path"}, Flags: []remoteParamSpec{s("purpose", "purpose"), b("dry_run", "dry-run"), b("yes", "yes")}},
		"folder rename":             {CommandPath: "folder rename", Method: "Pinax.Folder.Rename", ArgParams: []string{"path", "target_path"}, Flags: []remoteParamSpec{s("expected_revision", "expected-revision"), b("dry_run", "dry-run"), b("yes", "yes"), s("operation_id", "operation-id"), s("idempotency_key", "idempotency-key")}},
		"folder move":               {CommandPath: "folder move", Method: "Pinax.Folder.Move", ArgParams: []string{"path", "target_parent"}, Flags: []remoteParamSpec{b("dry_run", "dry-run"), b("yes", "yes")}},
		"folder delete":             {CommandPath: "folder delete", Method: "Pinax.Folder.Delete", ArgParams: []string{"path"}, Flags: []remoteParamSpec{b("empty_only", "empty-only"), b("dry_run", "dry-run"), b("yes", "yes")}},
		"folder adopt":              {CommandPath: "folder adopt", Method: "Pinax.Folder.Adopt", ArgParams: []string{"path"}, Flags: []remoteParamSpec{s("purpose", "purpose"), b("dry_run", "dry-run"), b("yes", "yes")}},
		"folder repair":             {CommandPath: "folder repair", Method: "Pinax.Folder.RepairPlan"},
		"inbox list":                {CommandPath: "inbox list", Method: "Pinax.Inbox.List"},
		"inbox show":                {CommandPath: "inbox show", Method: "Pinax.Inbox.Show", ArgParams: []string{"ref"}, Flags: []remoteParamSpec{s("display", "display")}},
		"inbox capture":             {CommandPath: "inbox capture", Method: "Pinax.Inbox.Capture", ArgParams: []string{"title"}, Flags: []remoteParamSpec{s("body", "body"), csv("tags", "tags"), s("slug", "slug"), b("dry_run", "dry-run"), b("yes", "yes"), s("operation_id", "operation-id"), s("idempotency_key", "idempotency-key")}},
		"inbox promote":             {CommandPath: "inbox promote", Method: "Pinax.Inbox.Promote", ArgParams: []string{"ref"}, Flags: []remoteParamSpec{s("to", "to"), s("group", "group"), s("folder", "folder"), s("kind", "kind"), b("dry_run", "dry-run"), b("yes", "yes")}},
		"inbox discard":             {CommandPath: "inbox discard", Method: "Pinax.Inbox.Discard", ArgParams: []string{"ref"}, Flags: []remoteParamSpec{b("dry_run", "dry-run"), b("yes", "yes")}},
		"inbox judgment":            {CommandPath: "inbox judgment", Method: "Pinax.Inbox.Judgment", Flags: []remoteParamSpec{s("note", "note"), i("limit", "limit"), b("dry_run", "dry-run"), s("attempt", "attempt"), s("actor", "actor"), b("yes", "yes")}},
		"memory list":               {CommandPath: "memory list", Method: "Pinax.Memory.List", Flags: []remoteParamSpec{s("type", "type"), s("entity", "entity"), b("include_draft", "include-draft"), b("include_superseded", "include-superseded"), b("include_expired", "include-expired"), b("include_rejected", "include-rejected"), i("limit", "limit")}},
		"memory capture":            {CommandPath: "memory capture", Method: "Pinax.Memory.Capture", Flags: []remoteParamSpec{s("type", "type"), s("subject", "subject"), s("predicate", "predicate"), s("object", "object"), s("body", "body"), s("status", "status"), s("confidence", "confidence"), s("source", "source"), s("source_span", "source-span"), sa("entities", "entity"), b("dry_run", "dry-run")}},
		"memory recall":             {CommandPath: "memory recall", Method: "Pinax.Memory.Recall", ArgParams: []string{"query"}, Flags: []remoteParamSpec{s("type", "type"), s("entity", "entity"), i("limit", "limit")}},
		"memory context":            {CommandPath: "memory context", Method: "Pinax.Memory.Context", ArgParams: []string{"task"}, Flags: []remoteParamSpec{s("type", "type"), s("entity", "entity"), i("limit", "limit")}},
		"memory stats":              {CommandPath: "memory stats", Method: "Pinax.Memory.Stats"},
		"monitor runs":              {CommandPath: "monitor runs", Method: "Pinax.Monitor.List", Flags: monitorFlags},
		"monitor show":              {CommandPath: "monitor show", Method: "Pinax.Monitor.Show", ArgParams: []string{"run_id"}},
		"monitor summary":           {CommandPath: "monitor summary", Method: "Pinax.Monitor.Summary", Flags: monitorFlags},
		"note list":                 {CommandPath: "note list", Method: "Pinax.Note.List", Flags: []remoteParamSpec{csv("tags", "tag"), s("project", "project"), {Key: "group", Flag: "group", FallbackFlag: "project"}, s("folder", "folder"), s("kind", "kind"), s("status", "status"), s("created_after", "created-after"), s("updated_before", "updated-before"), b("recent", "recent"), i("limit", "limit"), s("sort", "sort"), s("path_prefix", "path-prefix"), sa("properties", "property"), b("strict_properties", "strict-properties")}},
		"note show":                 withRemoteCommandPath(noteRead, "note show"),
		"note read":                 withRemoteCommandPath(noteRead, "note read"),
		"note preview":              withRemoteCommandPath(notePreview, "note preview"),
		"operation show":            {CommandPath: "operation show", Method: "Pinax.Operation.Get", ArgParams: []string{"operation_id"}},
		"operation reconcile":       {CommandPath: "operation reconcile", Method: "Pinax.Operation.Reconcile", ArgParams: []string{"operation_id"}},
		"project board show":        {CommandPath: "project board show", Method: "Pinax.ProjectBoard.Show", ArgParams: []string{"project"}, Flags: []remoteParamSpec{s("subproject", "subproject"), s("note_display", "note-display")}},
		"project subproject list":   {CommandPath: "project subproject list", Method: "Pinax.Project.Subproject.List", ArgParams: []string{"project"}},
		"project subproject show":   {CommandPath: "project subproject show", Method: "Pinax.Project.Subproject.Show", ArgParams: []string{"project", "subproject"}},
		"project subproject create": {CommandPath: "project subproject create", Method: "Pinax.Project.Subproject.Create", ArgParams: []string{"project", "subproject"}, Flags: []remoteParamSpec{s("title", "title"), s("template", "template"), b("yes", "yes")}},
		"project item move":         {CommandPath: "project item move", Method: "Pinax.ProjectItem.Plan", ArgParams: []string{"item_id", "column"}, Const: map[string]string{"action": "move"}, Flags: []remoteParamSpec{b("yes", "yes")}},
		"project item archive":      {CommandPath: "project item archive", Method: "Pinax.ProjectItem.Plan", ArgParams: []string{"item_id"}, Const: map[string]string{"action": "archive"}, Flags: []remoteParamSpec{b("yes", "yes")}},
	}
})

func withRemoteCommandPath(spec remoteCommandSpec, path string) remoteCommandSpec {
	spec.CommandPath = path
	return spec
}

func remoteCommandRegistrySnapshot() map[string]remoteCommandSpec {
	reg := remoteCommandRegistry()
	snapshot := make(map[string]remoteCommandSpec, len(reg))
	for path, spec := range reg {
		snapshot[path] = spec
	}
	return snapshot
}

// remoteSupportedRPCMethods returns the command path → RPC method mapping used
// by the coverage report.
func remoteSupportedRPCMethods() map[string]string {
	reg := remoteCommandRegistry()
	methods := make(map[string]string, len(reg))
	for path, spec := range reg {
		methods[path] = spec.Method
	}
	return methods
}

// remoteRPCRequestForCommand assembles the RPC request for a command instance
// from the registry, enforcing positional arity.
func remoteRPCRequestForCommand(cmd *cobra.Command, args []string) (pinaxclient.RPCRequest, bool) {
	commandPath := strings.TrimPrefix(cmd.CommandPath(), "pinax ")
	if legacy := cmd.Annotations["resource.legacy"]; legacy != "" {
		commandPath = legacy
	}
	spec, ok := remoteCommandRegistry()[commandPath]
	if !ok {
		return pinaxclient.RPCRequest{}, false
	}
	if len(args) != len(spec.ArgParams) {
		return pinaxclient.RPCRequest{}, false
	}
	params := map[string]any{}
	for key, value := range spec.Const {
		params[key] = value
	}
	for i, key := range spec.ArgParams {
		params[key] = args[i]
	}
	for _, param := range spec.Flags {
		value, ok := remoteFlagValue(cmd, param)
		if !ok {
			continue
		}
		params[param.Key] = value
	}
	return pinaxclient.RPCRequest{Method: spec.Method, Params: params}, true
}

func remoteFlagValue(cmd *cobra.Command, param remoteParamSpec) (any, bool) {
	switch param.Kind {
	case remoteFlagBool:
		return boolFlag(cmd, param.Flag), true
	case remoteFlagInt:
		return intFlag(cmd, param.Flag), true
	case remoteFlagStringArray:
		return stringArrayFlag(cmd, param.Flag), true
	case remoteFlagCSV:
		return splitCSV(stringFlag(cmd, param.Flag)), true
	default:
		value := stringFlag(cmd, param.Flag)
		if value == "" && param.FallbackFlag != "" {
			value = stringFlag(cmd, param.FallbackFlag)
		}
		return value, true
	}
}

// sfb are shorthand constructors for remoteParamSpec entries, keeping the
// registrations next to command definitions compact.
func s(key, flag string) remoteParamSpec { return remoteParamSpec{Key: key, Flag: flag} }
func b(key, flag string) remoteParamSpec {
	return remoteParamSpec{Key: key, Flag: flag, Kind: remoteFlagBool}
}
func i(key, flag string) remoteParamSpec {
	return remoteParamSpec{Key: key, Flag: flag, Kind: remoteFlagInt}
}
func sa(key, flag string) remoteParamSpec {
	return remoteParamSpec{Key: key, Flag: flag, Kind: remoteFlagStringArray}
}
func csv(key, flag string) remoteParamSpec {
	return remoteParamSpec{Key: key, Flag: flag, Kind: remoteFlagCSV}
}
