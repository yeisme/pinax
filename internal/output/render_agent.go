package output

import (
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"strings"
	"sync"

	"github.com/yeisme/pinax/internal/domain"
)

func renderAgentWithOptions(w io.Writer, p domain.Projection, opts RenderOptions) error {
	lines := []string{
		"spec_version=" + p.SpecVersion,
		"mode=agent",
		"command=" + p.Command,
		"status=" + p.Status,
	}
	keys := make([]string, 0, len(p.Facts))
	for key := range p.Facts {
		keys = append(keys, key)
	}
	sortFactKeys(keys)
	for _, key := range keys {
		lines = append(lines, "fact."+key+"="+quoteAgentValue(p.Facts[key]))
	}
	if p.Error != nil {
		lines = append(lines, "error.code="+quoteAgentValue(p.Error.Code))
		if p.Error.Message != "" {
			lines = append(lines, "error.message="+quoteAgentValue(p.Error.Message))
		}
		if p.Error.Hint != "" {
			lines = append(lines, "error.hint="+quoteAgentValue(p.Error.Hint))
		}
	}
	if data, ok := p.Data.(map[string]any); ok {
		if candidates, ok := data["candidates"].([]domain.Note); ok {
			for i, note := range candidates {
				prefix := fmt.Sprintf("candidate.%d.", i+1)
				lines = append(lines, prefix+"path="+quoteAgentValue(note.Path))
				lines = append(lines, prefix+"note_id="+quoteAgentValue(note.ID))
				lines = append(lines, prefix+"title="+quoteAgentValue(note.Title))
			}
		}
		if candidates, ok := data["candidates"].([]domain.VaultObjectCandidate); ok {
			for i, candidate := range candidates {
				prefix := fmt.Sprintf("candidate.%d.", i+1)
				lines = append(lines, prefix+"object_kind="+quoteAgentValue(string(candidate.ObjectKind)))
				lines = append(lines, prefix+"path="+quoteAgentValue(candidate.Path))
				if candidate.NoteID != "" {
					lines = append(lines, prefix+"note_id="+quoteAgentValue(candidate.NoteID))
				}
				if candidate.Title != "" {
					lines = append(lines, prefix+"title="+quoteAgentValue(candidate.Title))
				}
				if candidate.ManagedStatus != "" {
					lines = append(lines, prefix+"managed_status="+quoteAgentValue(candidate.ManagedStatus))
				}
			}
		}
		if recommendations := agentRecommendationMaps(data["recommendations"]); len(recommendations) > 0 {
			for i, recommendation := range recommendations {
				prefix := fmt.Sprintf("recommendation.%d.", i)
				keys := make([]string, 0, len(recommendation))
				for key := range recommendation {
					keys = append(keys, key)
				}
				sortFactKeys(keys)
				for _, key := range keys {
					lines = append(lines, prefix+key+"="+quoteAgentValue(agentScalarValue(recommendation[key])))
				}
			}
		}
	}
	lines = appendAgentDataListLines(lines, p)
	lines = appendAgentCommandLists(lines, p)
	lines = appendAgentCommandDetails(lines, p)
	lines = appendNoteLinkAgentLines(lines, p)
	lines = appendRepairPlanAgentLines(lines, p)
	lines = appendRemoteVaultAgentLines(lines, p)
	lines = appendDatabaseSchemaAgentLines(lines, p)
	lines = appendSyncOperationAgentLines(lines, p, opts)
	lines = appendPublishThemeEjectAgentLines(lines, p)
	lines = appendPlanningSelectedAgentLines(lines, p)
	lines = appendSearchFacetAgentLines(lines, p)
	lines = appendSearchShowAgentLines(lines, p)
	lines = appendBrowseAgentLines(lines, p)
	lines = appendLearningProjectAgentLines(lines, p)
	for _, action := range p.Actions {
		lines = append(lines, "action."+action.Name+"="+quoteAgentValue(agentActionCommand(p.Command, action.Command)))
	}
	_, err := fmt.Fprintln(w, strings.Join(lines, "\n"))
	return err
}

type agentCommandListSpec struct {
	Prefix string
	Path   []string
	Limit  int
	Fields []agentListField
}

type agentCommandDetailSpec struct {
	Prefix  string
	DataKey string
	Fields  []agentListField
}

var agentCommandListSpecs = map[string]agentCommandListSpec{
	"commands.list":          {Prefix: "catalog", Path: []string{"commands"}, Limit: -1, Fields: []agentListField{{"name", []string{"name"}}, {"visibility", []string{"visibility"}}, {"group", []string{"group"}}, {"summary", []string{"summary"}}}},
	"backend.capabilities":   {Prefix: "capability", Path: []string{"capabilities"}, Limit: 10, Fields: []agentListField{{"name", []string{"name"}}, {"supported", []string{"supported"}}}},
	"publish.plan":           {Prefix: "publish_item", Path: []string{"plan", "selected"}, Limit: 10, Fields: []agentListField{{"id", []string{"id"}}, {"kind", []string{"kind"}}, {"title", []string{"title"}}, {"source_path", []string{"source_path"}}, {"output_path", []string{"output_path"}}}},
	"collection.import":      {Prefix: "collection_item", Path: []string{"plan", "plans"}, Limit: 10, Fields: []agentListField{{"item_id", []string{"item_id"}}, {"title", []string{"title"}}, {"note_path", []string{"note_path"}}, {"prompt_asset_id", []string{"prompt_asset_id"}}, {"note_status", []string{"note_status"}}, {"prompt_status", []string{"prompt_status"}}}},
	"collection.diff":        {Prefix: "collection_item", Path: []string{"plan", "plans"}, Limit: 10, Fields: []agentListField{{"item_id", []string{"item_id"}}, {"title", []string{"title"}}, {"note_path", []string{"note_path"}}, {"prompt_asset_id", []string{"prompt_asset_id"}}, {"note_status", []string{"note_status"}}, {"prompt_status", []string{"prompt_status"}}}},
	"plan.actions":           {Prefix: "action_task", Path: []string{"draft", "tasks"}, Limit: 10, Fields: []agentListField{{"action_id", []string{"action_id"}}, {"task_id", []string{"task_id"}}, {"title", []string{"title"}}, {"kind", []string{"kind"}}, {"priority", []string{"priority"}}, {"project_slug", []string{"project_slug"}}, {"reason", []string{"reason"}}, {"requires_confirmation", []string{"requires_confirmation"}}}},
	"brain.answer":           {Prefix: "brain_source", Path: []string{"sources"}, Limit: 10, Fields: []agentListField{{"kind", []string{"kind"}}, {"id", []string{"id"}}, {"path", []string{"path"}}, {"title", []string{"title"}}, {"trust", []string{"trust"}}, {"fresh", []string{"fresh"}}}},
	"brain.maintenance_plan": {Prefix: "brain_operation", Path: []string{"operations"}, Limit: 10, Fields: []agentListField{{"kind", []string{"kind"}}, {"risk", []string{"risk"}}, {"status", []string{"status"}}, {"evidence", []string{"evidence"}}, {"next_action", []string{"next_action.command"}}}},
	"metadata.plan":          {Prefix: "operation", Path: []string{"operations"}, Limit: 10, Fields: []agentListField{{"kind", []string{"kind"}}, {"path", []string{"path"}}, {"target", []string{"target"}}, {"reason", []string{"reason"}}, {"status", []string{"status"}}}},
	"folder.create":          {Prefix: "folder_effect", Path: []string{"plan", "effects"}, Limit: 10, Fields: []agentListField{{"kind", []string{"kind"}}, {"path", []string{"path"}}, {"target", []string{"target"}}, {"reason", []string{"reason"}}, {"status", []string{"status"}}}},
	"folder.adopt":           {Prefix: "folder_effect", Path: []string{"plan", "effects"}, Limit: 10, Fields: []agentListField{{"kind", []string{"kind"}}, {"path", []string{"path"}}, {"target", []string{"target"}}, {"reason", []string{"reason"}}, {"status", []string{"status"}}}},
	"folder.delete":          {Prefix: "folder_effect", Path: []string{"plan", "effects"}, Limit: 10, Fields: []agentListField{{"kind", []string{"kind"}}, {"path", []string{"path"}}, {"target", []string{"target"}}, {"reason", []string{"reason"}}, {"status", []string{"status"}}}},
	"folder.rename":          {Prefix: "folder_effect", Path: []string{"plan", "effects"}, Limit: 10, Fields: []agentListField{{"kind", []string{"kind"}}, {"path", []string{"path"}}, {"target", []string{"target"}}, {"reason", []string{"reason"}}, {"status", []string{"status"}}}},
	"folder.move":            {Prefix: "folder_effect", Path: []string{"plan", "effects"}, Limit: 10, Fields: []agentListField{{"kind", []string{"kind"}}, {"path", []string{"path"}}, {"target", []string{"target"}}, {"reason", []string{"reason"}}, {"status", []string{"status"}}}},
}

var agentCommandDetailSpecs = map[string]agentCommandDetailSpec{
	"asset.show":           {Prefix: "asset_detail.", DataKey: "asset", Fields: []agentListField{{"path", []string{"path"}}, {"filename", []string{"filename"}}, {"media_type", []string{"media_type"}}, {"size_bytes", []string{"size_bytes", "size"}}, {"managed_status", []string{"managed_status"}}, {"sha256", []string{"sha256"}}, {"display_path", []string{"display_path"}}}},
	"profile.show":         {Prefix: "profile_detail.", DataKey: "profile", Fields: []agentListField{{"name", []string{"name"}}, {"endpoint", []string{"endpoint"}}, {"workspace", []string{"workspace"}}, {"device", []string{"device"}}, {"default_scope", []string{"default_scope"}}}},
	"backend.show":         {Prefix: "backend_detail.", DataKey: "profile", Fields: []agentListField{{"name", []string{"name"}}, {"kind", []string{"kind"}}, {"bucket", []string{"bucket"}}, {"region", []string{"region"}}, {"prefix", []string{"prefix"}}, {"profile", []string{"profile"}}, {"credential_source", []string{"credential_source"}}, {"capabilities", []string{"capabilities"}}}},
	"record.history":       {Prefix: "record_detail.", Fields: []agentListField{{"note_id", []string{"note_id"}}, {"path", []string{"path"}}, {"title", []string{"title"}}, {"lifecycle", []string{"lifecycle"}}, {"record_version", []string{"record_version"}}, {"ledger_seq", []string{"ledger_seq"}}}},
	"project.item.add":     {Prefix: "project_item.", DataKey: "item", Fields: []agentListField{{"item_id", []string{"item_id"}}, {"title", []string{"title"}}, {"column", []string{"column"}}, {"source_kind", []string{"source_kind"}}, {"note_id", []string{"note_id"}}, {"path", []string{"path"}}, {"project", []string{"project"}}, {"subproject", []string{"subproject"}}, {"status", []string{"status"}}, {"priority", []string{"priority"}}, {"labels", []string{"labels"}}, {"writable", []string{"writable"}}}},
	"project.item.move":    {Prefix: "project_item.", DataKey: "item", Fields: []agentListField{{"item_id", []string{"item_id"}}, {"title", []string{"title"}}, {"column", []string{"column"}}, {"source_kind", []string{"source_kind"}}, {"note_id", []string{"note_id"}}, {"path", []string{"path"}}, {"project", []string{"project"}}, {"subproject", []string{"subproject"}}, {"status", []string{"status"}}, {"priority", []string{"priority"}}, {"labels", []string{"labels"}}, {"writable", []string{"writable"}}}},
	"project.item.archive": {Prefix: "project_item.", DataKey: "item", Fields: []agentListField{{"item_id", []string{"item_id"}}, {"title", []string{"title"}}, {"column", []string{"column"}}, {"source_kind", []string{"source_kind"}}, {"note_id", []string{"note_id"}}, {"path", []string{"path"}}, {"project", []string{"project"}}, {"subproject", []string{"subproject"}}, {"status", []string{"status"}}, {"priority", []string{"priority"}}, {"labels", []string{"labels"}}, {"writable", []string{"writable"}}}},
	"project.item.plan":    {Prefix: "project_item.", DataKey: "item", Fields: []agentListField{{"item_id", []string{"item_id"}}, {"title", []string{"title"}}, {"column", []string{"column"}}, {"source_kind", []string{"source_kind"}}, {"note_id", []string{"note_id"}}, {"path", []string{"path"}}, {"project", []string{"project"}}, {"subproject", []string{"subproject"}}, {"status", []string{"status"}}, {"priority", []string{"priority"}}, {"labels", []string{"labels"}}, {"writable", []string{"writable"}}}},
	"project.item.show":    {Prefix: "project_item.", DataKey: "item", Fields: []agentListField{{"item_id", []string{"item_id"}}, {"title", []string{"title"}}, {"column", []string{"column"}}, {"source_kind", []string{"source_kind"}}, {"note_id", []string{"note_id"}}, {"path", []string{"path"}}, {"project", []string{"project"}}, {"subproject", []string{"subproject"}}, {"status", []string{"status"}}, {"priority", []string{"priority"}}, {"labels", []string{"labels"}}, {"writable", []string{"writable"}}}},
}

func appendAgentFields(lines []string, prefix string, obj map[string]any, fields []agentListField) []string {
	for _, field := range fields {
		if value := firstDataPathString(obj, field.Paths...); value != "" {
			lines = append(lines, prefix+field.Key+"="+quoteAgentValue(value))
		}
	}
	return lines
}

func appendAgentIndexedMaps(lines []string, listPrefix string, items []map[string]any, limit int, fields []agentListField) []string {
	if limit > 0 && len(items) > limit {
		items = items[:limit]
	}
	for i, item := range items {
		lines = appendAgentFields(lines, fmt.Sprintf("%s.%d.", listPrefix, i+1), item, fields)
	}
	return lines
}

func appendAgentCommandLists(lines []string, p domain.Projection) []string {
	spec, ok := agentCommandListSpecs[p.Command]
	if !ok {
		return lines
	}
	return appendAgentIndexedMaps(lines, spec.Prefix, dataListMaps(p.Data, spec.Path...), spec.Limit, spec.Fields)
}

func appendAgentCommandDetails(lines []string, p domain.Projection) []string {
	spec, ok := agentCommandDetailSpecs[p.Command]
	if !ok {
		return lines
	}
	obj, ok := dataMap(p.Data)
	if !ok {
		return lines
	}
	if spec.DataKey != "" {
		obj, ok = dataMap(obj[spec.DataKey])
		if !ok {
			return lines
		}
	}
	return appendAgentFields(lines, spec.Prefix, obj, spec.Fields)
}

func appendRepairPlanAgentLines(lines []string, p domain.Projection) []string {
	if p.Command != "repair.list" {
		return lines
	}
	plans := dataListMaps(p.Data, "plans")
	if len(plans) > 10 {
		plans = plans[:10]
	}
	fields := []agentListField{{"plan_id", []string{"plan_id"}}, {"status", []string{"status"}}, {"created_at", []string{"created_at"}}, {"expires_at", []string{"expires_at"}}, {"saved_path", []string{"saved_path"}}}
	for i, plan := range plans {
		prefix := fmt.Sprintf("repair_plan.%d.", i+1)
		lines = appendAgentFields(lines, prefix, plan, fields)
		lines = append(lines, prefix+"operations="+fmt.Sprint(dataPathLen(plan, "operations")))
	}
	return lines
}

func appendRemoteVaultAgentLines(lines []string, p domain.Projection) []string {
	if p.Command != "vault.remote.list" {
		return lines
	}
	return appendAgentIndexedMaps(lines, "remote_vault", remoteVaultRows(p.Data), 10, []agentListField{
		{"profile", []string{"profile"}}, {"selector", []string{"selector"}}, {"label", []string{"label"}}, {"workspace", []string{"workspace"}}, {"revision", []string{"revision"}},
	})
}

func appendDatabaseSchemaAgentLines(lines []string, p domain.Projection) []string {
	if p.Command != "database.schema.show" {
		return lines
	}
	root, ok := dataMap(p.Data)
	if !ok {
		return lines
	}
	property, ok := dataMap(root["property"])
	if !ok {
		return lines
	}
	validation, _ := dataMap(root["validation"])
	fields := []struct {
		key   string
		value string
	}{
		{key: "name", value: p.Facts["property"]},
		{key: "type", value: firstDataPathString(property, "type")},
		{key: "values", value: firstDataPathString(property, "values")},
		{key: "updated_at", value: firstDataPathString(property, "updated_at")},
		{key: "validation_status", value: firstDataPathString(validation, "status")},
		{key: "checked_values", value: firstDataPathString(validation, "checked_values")},
		{key: "invalid_values", value: firstDataPathString(validation, "invalid_values")},
	}
	for _, field := range fields {
		if field.value != "" {
			lines = append(lines, "schema_property."+field.key+"="+quoteAgentValue(field.value))
		}
	}
	return lines
}

func agentRecommendationMaps(value any) []map[string]any {
	if value == nil {
		return nil
	}
	payload, err := json.Marshal(value)
	if err != nil {
		return nil
	}
	var recommendations []map[string]any
	if err := json.Unmarshal(payload, &recommendations); err != nil {
		return nil
	}
	return recommendations
}

type agentListField struct {
	Key   string
	Paths []string
}

type agentListSpec struct {
	Prefix string
	Path   []string
	Fields []agentListField
}

func appendAgentDataListLines(lines []string, p domain.Projection) []string {
	for _, spec := range agentListSpecs() {
		items := dataListMaps(p.Data, spec.Path...)
		if len(items) == 0 {
			continue
		}
		lines = appendAgentIndexedMaps(lines, spec.Prefix, items, 10, spec.Fields)
	}
	return lines
}

func agentListSpecs() []agentListSpec {
	return []agentListSpec{
		{Prefix: "note", Path: []string{"notes"}, Fields: []agentListField{{"path", []string{"path"}}, {"title", []string{"title"}}, {"note_id", []string{"id", "note_id"}}, {"kind", []string{"kind"}}, {"status", []string{"status"}}, {"project", []string{"project"}}, {"updated_at", []string{"updated_at"}}}},
		{Prefix: "note", Path: []string{"result", "notes"}, Fields: []agentListField{{"path", []string{"path"}}, {"title", []string{"title"}}, {"note_id", []string{"id", "note_id"}}, {"kind", []string{"kind"}}, {"status", []string{"status"}}, {"project", []string{"project"}}, {"updated_at", []string{"updated_at"}}}},
		{Prefix: "issue", Path: []string{"issues"}, Fields: []agentListField{{"code", []string{"code", "issue_code"}}, {"severity", []string{"severity"}}, {"path", []string{"path"}}, {"field", []string{"field"}}, {"operation", []string{"operation"}}, {"note_id", []string{"note_id"}}, {"message", []string{"message"}}}},
		{Prefix: "warning", Path: []string{"warnings"}, Fields: []agentListField{{"source", []string{"source"}}, {"path", []string{"path"}}, {"line", []string{"line"}}, {"message", []string{"message"}}}},
		{Prefix: "delete_candidate", Path: []string{"delete_candidates"}, Fields: []agentListField{{"run_id", []string{"run_id"}}, {"name", []string{"name"}}, {"command", []string{"command"}}, {"status", []string{"status"}}, {"template", []string{"template"}}, {"target_note", []string{"target_note"}}, {"created_at", []string{"created_at"}}}},
		{Prefix: "result", Path: []string{"results"}, Fields: []agentListField{{"prompt_asset_id", []string{"prompt_asset_id"}}, {"path", []string{"note.path", "path"}}, {"title", []string{"note.title", "title"}}, {"note_id", []string{"note.id", "note_id"}}, {"kind", []string{"note.kind", "kind"}}, {"status", []string{"note.status", "status"}}, {"snippet", []string{"snippet"}}, {"score", []string{"score"}}, {"trust", []string{"trust"}}, {"fresh", []string{"fresh"}}}},
		{Prefix: "template", Path: []string{"templates"}, Fields: []agentListField{{"name", []string{"name"}}, {"source", []string{"source"}}, {"kind", []string{"kind"}}, {"scenario_id", []string{"scenario_id"}}, {"template_kind", []string{"template_kind"}}, {"maturity", []string{"maturity"}}, {"lifecycle", []string{"lifecycle"}}, {"pack", []string{"pack.id"}}, {"write_boundary", []string{"output_policy.write_boundary"}}}},
		{Prefix: "prompt_asset", Path: []string{"prompt_assets"}, Fields: []agentListField{{"id", []string{"prompt_asset_id", "PromptAssetID"}}, {"title", []string{"title", "Title"}}, {"domain", []string{"domain", "Domain"}}, {"lifecycle", []string{"lifecycle", "Lifecycle"}}, {"permission", []string{"permission", "Permission"}}, {"owner_project", []string{"owner_project", "OwnerProject"}}, {"current_version_id", []string{"current_version_id", "CurrentVersionID"}}}},
		{Prefix: "entry", Path: []string{"entries"}, Fields: []agentListField{{"event_id", []string{"event_id"}}, {"source", []string{"source"}}, {"kind", []string{"kind"}}, {"status", []string{"status"}}, {"severity", []string{"severity"}}, {"object_ref", []string{"object_ref"}}, {"path", []string{"path"}}, {"run_id", []string{"run_id"}}, {"ts", []string{"ts", "timestamp"}}}},
		{Prefix: "trash", Path: []string{"entries"}, Fields: []agentListField{{"object_kind", []string{"object_kind"}}, {"object_id", []string{"object_id"}}, {"title", []string{"title"}}, {"trash_path", []string{"trash_path"}}, {"old_path", []string{"old_path"}}, {"deleted_at", []string{"deleted_at"}}, {"expires_at", []string{"expires_at"}}}},
		{Prefix: "event", Path: []string{"events"}, Fields: []agentListField{{"seq", []string{"seq"}}, {"type", []string{"type"}}, {"run_id", []string{"run_id"}}, {"direction", []string{"direction"}}, {"kind", []string{"kind"}}, {"path", []string{"path"}}, {"path_hash", []string{"path_hash"}}, {"from_path", []string{"from_path"}}, {"to_path", []string{"to_path"}}, {"operation_status", []string{"operation_status"}}, {"status", []string{"status"}}, {"backend_kind", []string{"backend_kind"}}, {"target", []string{"target"}}, {"ts", []string{"ts", "timestamp"}}}},
		{Prefix: "run", Path: []string{"runs"}, Fields: []agentListField{{"run_id", []string{"run_id"}}, {"command", []string{"command"}}, {"direction", []string{"direction"}}, {"status", []string{"status"}}, {"backend_kind", []string{"backend_kind"}}, {"duration_ms", []string{"duration_ms"}}, {"started_at", []string{"started_at", "created_at"}}}},
		{Prefix: "backend", Path: []string{"registry", "backends"}, Fields: []agentListField{{"name", []string{"name"}}, {"kind", []string{"kind"}}, {"bucket", []string{"bucket"}}, {"region", []string{"region"}}, {"prefix", []string{"prefix"}}, {"profile", []string{"profile"}}, {"credential_source", []string{"credential_source"}}, {"capabilities", []string{"capabilities"}}}},
		{Prefix: "asset", Path: []string{"assets"}, Fields: []agentListField{{"path", []string{"path"}}, {"filename", []string{"filename"}}, {"media_type", []string{"media_type"}}, {"size_bytes", []string{"size_bytes", "size"}}, {"managed_status", []string{"managed_status"}}}},
		{Prefix: "memory_record", Path: []string{"records"}, Fields: []agentListField{{"id", []string{"id"}}, {"type", []string{"type"}}, {"subject", []string{"subject"}}, {"predicate", []string{"predicate"}}, {"object", []string{"object"}}, {"status", []string{"status"}}, {"source_uri", []string{"source_uri"}}, {"confidence", []string{"confidence"}}}},
		{Prefix: "memory_match", Path: []string{"matches"}, Fields: []agentListField{{"id", []string{"id"}}, {"type", []string{"type"}}, {"subject", []string{"subject"}}, {"object", []string{"object"}}, {"status", []string{"status"}}, {"score", []string{"score"}}, {"recall_reason", []string{"recall_reason"}}}},
		{Prefix: "plugin", Path: []string{"plugins"}, Fields: []agentListField{{"id", []string{"id"}}, {"name", []string{"name"}}, {"version", []string{"version"}}, {"runtime", []string{"runtime"}}, {"enabled", []string{"enabled"}}, {"scope", []string{"scope"}}, {"capability_count", []string{"capability_count"}}}},
		{Prefix: "permission_grant", Path: []string{"grants"}, Fields: []agentListField{{"permission", []string{"permission"}}, {"capability", []string{"capability"}}, {"granted_at", []string{"granted_at"}}}},
		{Prefix: "property", Path: []string{"properties"}, Fields: []agentListField{{"name", []string{"name"}}, {"type", []string{"type"}}, {"values", []string{"values"}}, {"updated_at", []string{"updated_at"}}}},
		{Prefix: "provider", Path: []string{"providers"}, Fields: []agentListField{{"name", []string{"name"}}, {"default_model", []string{"default_model"}}, {"configured", []string{"configured"}}, {"credential_source", []string{"credential_source"}}, {"local_only", []string{"local_only"}}, {"requires_credential", []string{"requires_credential"}}}},
		{Prefix: "profile", Path: []string{"profiles"}, Fields: []agentListField{{"name", []string{"name"}}, {"target", []string{"target"}}, {"renderer", []string{"renderer"}}, {"title", []string{"site.title"}}, {"theme", []string{"site.theme.value"}}, {"endpoint", []string{"endpoint"}}, {"workspace", []string{"workspace"}}, {"device", []string{"device"}}, {"default_scope", []string{"default_scope"}}, {"default", []string{"default"}}}},
		{Prefix: "doc_provider", Path: []string{"providers"}, Fields: []agentListField{{"target", []string{"target"}}, {"provider", []string{"provider"}}}},
		{Prefix: "doc_mapping", Path: []string{"mappings"}, Fields: []agentListField{{"note_id", []string{"note_id"}}, {"target", []string{"target"}}, {"provider", []string{"provider"}}, {"publish_status", []string{"publish_status"}}, {"renderer", []string{"renderer"}}, {"remote_path", []string{"remote_path"}}, {"updated_at", []string{"updated_at"}}}},
		{Prefix: "theme", Path: []string{"themes"}, Fields: []agentListField{{"name", []string{"name"}}, {"source", []string{"source"}}, {"contract", []string{"contract_version"}}}},
		{Prefix: "token", Path: []string{"tokens"}, Fields: []agentListField{{"id", []string{"id"}}, {"label", []string{"label"}}, {"created_at", []string{"created_at"}}, {"scope", []string{"scope"}}, {"expires_at", []string{"expires_at"}}}},
		{Prefix: "view", Path: []string{"views"}, Fields: []agentListField{{"name", []string{"name"}}, {"group", []string{"group"}}, {"folder", []string{"folder"}}, {"kind", []string{"kind"}}, {"status", []string{"status"}}, {"sort", []string{"sort"}}, {"display", []string{"display.mode"}}, {"query", []string{"query"}}}},
		{Prefix: "route", Path: []string{"routes"}, Fields: []agentListField{{"id", []string{"id", "route_id"}}, {"method", []string{"method"}}, {"path", []string{"path"}}, {"rpc_method", []string{"rpc_method"}}, {"command", []string{"command"}}, {"surface", []string{"surface"}}}},
		{Prefix: "object", Path: []string{"objects"}, Fields: []agentListField{{"key", []string{"key"}}, {"path", []string{"path"}}, {"size_bytes", []string{"size_bytes"}}, {"updated_at", []string{"updated_at"}}}},
		{Prefix: "subproject", Path: []string{"subprojects"}, Fields: []agentListField{{"slug", []string{"subproject", "slug"}}, {"title", []string{"title"}}, {"workspace_path", []string{"workspace_path"}}, {"status", []string{"status"}}}},
		{Prefix: "item", Path: []string{"board", "items"}, Fields: []agentListField{{"item_id", []string{"item_id"}}, {"title", []string{"title"}}, {"column", []string{"column"}}, {"path", []string{"path"}}, {"project", []string{"project"}}, {"subproject", []string{"subproject"}}, {"workspace_path", []string{"workspace_path"}}, {"source_kind", []string{"source_kind"}}, {"source_status", []string{"source_status"}}, {"note_id", []string{"note_id"}}, {"status", []string{"status"}}, {"priority", []string{"priority"}}, {"labels", []string{"labels"}}, {"writable", []string{"writable"}}}},
	}
}

func appendNoteLinkAgentLines(lines []string, p domain.Projection) []string {
	if p.Command != "note.links" && p.Command != "note.backlinks" {
		return lines
	}
	links := dataListMaps(p.Data, "links")
	if p.Command == "note.backlinks" {
		links = dataListMaps(p.Data, "backlinks")
	}
	limit := len(links)
	if limit > 10 {
		limit = 10
	}
	for i, link := range links[:limit] {
		prefix := fmt.Sprintf("link.%d.", i+1)
		for _, field := range []agentListField{{"source_path", []string{"source_path"}}, {"kind", []string{"kind"}}, {"status", []string{"status"}}, {"target", []string{"target"}}, {"target_path", []string{"target_path"}}, {"target_note_id", []string{"target_note_id"}}, {"target_title", []string{"target_title"}}, {"line", []string{"line"}}} {
			value := firstDataPathString(link, field.Paths...)
			if value != "" {
				lines = append(lines, prefix+field.Key+"="+quoteAgentValue(value))
			}
		}
		candidates := agentLinkCandidateMaps(link["candidates"])
		if len(candidates) == 0 {
			continue
		}
		lines = append(lines, prefix+"candidate_count="+quoteAgentValue(fmt.Sprint(len(candidates))))
		candidateLimit := len(candidates)
		if candidateLimit > 5 {
			candidateLimit = 5
		}
		for c, candidate := range candidates[:candidateLimit] {
			candidatePrefix := fmt.Sprintf("%scandidate.%d.", prefix, c+1)
			for _, field := range []agentListField{{"path", []string{"path"}}, {"title", []string{"title"}}, {"note_id", []string{"note_id"}}} {
				value := firstDataPathString(candidate, field.Paths...)
				if value != "" {
					lines = append(lines, candidatePrefix+field.Key+"="+quoteAgentValue(value))
				}
			}
		}
	}
	return lines
}

func agentLinkCandidateMaps(value any) []map[string]any {
	if value == nil {
		return nil
	}
	payload, err := json.Marshal(value)
	if err != nil {
		return nil
	}
	var items []map[string]any
	if err := json.Unmarshal(payload, &items); err != nil {
		return nil
	}
	return items
}

func appendSyncOperationAgentLines(lines []string, p domain.Projection, opts RenderOptions) []string {
	switch p.Command {
	case "sync", "sync.all", "sync.all.pull", "sync.all.push", "sync.diff", "sync.push", "sync.pull", "sync.logs.show":
	default:
		return lines
	}
	if root, ok := dataMap(p.Data); ok {
		if view, ok := dataMap(root["sync_view"]); ok {
			changes := dataListMaps(view, "changes")
			limit := syncPreviewLimit(opts, len(changes))
			if limit > len(changes) {
				limit = len(changes)
			}
			lines = append(lines, "fact.sync.change_total="+fmt.Sprint(len(changes)))
			lines = append(lines, "fact.sync.change_shown="+fmt.Sprint(limit))
			lines = append(lines, "fact.sync.change_truncated="+fmt.Sprint(limit < len(changes)))
			changeFields := []agentListField{{"code", []string{"code"}}, {"state", []string{"state"}}, {"path", []string{"path"}}, {"from_path", []string{"from_path"}}, {"to_path", []string{"to_path"}}, {"operation", []string{"operation"}}, {"side", []string{"side"}}, {"size_bytes", []string{"size_bytes"}}}
			legacyFields := []agentListField{{"kind", []string{"operation"}}, {"path", []string{"path", "to_path", "from_path"}}, {"status", []string{"state"}}}
			for i, change := range changes[:limit] {
				lines = appendAgentFields(lines, fmt.Sprintf("change.%d.", i+1), change, changeFields)
				// Preserve the legacy operation.* projection as an additive compatibility surface.
				lines = appendAgentFields(lines, fmt.Sprintf("operation.%d.", i+1), change, legacyFields)
			}
			if content, ok := dataMap(root["content_diff"]); ok {
				for _, field := range []string{"file_count", "shown", "total_lines", "total_bytes", "truncated"} {
					if value := dataPathString(content, field); value != "" {
						lines = append(lines, "fact.sync.content_diff."+field+"="+quoteAgentValue(value))
					}
				}
			}
			return lines
		}
	}
	return appendAgentIndexedMaps(lines, "operation", dataListMaps(p.Data, "plan", "operations"), 10, []agentListField{
		{"kind", []string{"kind"}}, {"path", []string{"path"}}, {"status", []string{"status"}}, {"blob_id", []string{"blob_id"}}, {"path_hash", []string{"path_hash"}},
	})
}

func appendPublishThemeEjectAgentLines(lines []string, p domain.Projection) []string {
	if p.Command != "publish.theme.eject" {
		return lines
	}
	files := dataListScalars(p.Data, "files")
	if len(files) > 20 {
		files = files[:20]
	}
	for i, file := range files {
		lines = append(lines, fmt.Sprintf("file.%d.path=%s", i+1, quoteAgentValue(file)))
	}
	return lines
}

func appendPlanningSelectedAgentLines(lines []string, p domain.Projection) []string {
	switch p.Command {
	case "plan.daily", "plan.weekly", "plan.monthly":
		return appendAgentIndexedMaps(lines, "plan_task", planningSelectedTaskRows(p.Data), 10, []agentListField{
			{"task_id", []string{"id"}}, {"title", []string{"title"}}, {"status", []string{"status"}}, {"source", []string{"source"}}, {"priority", []string{"priority"}}, {"reason", []string{"reason"}}, {"section_id", []string{"section_id"}}, {"section_title", []string{"section_title"}},
		})
	}
	return lines
}

// appendSearchFacetAgentLines 输出 facets.<dimension>.<value>=<count> 稳定 key=value。
func appendSearchFacetAgentLines(lines []string, p domain.Projection) []string {
	if p.Command != "note.search" {
		return lines
	}
	root, ok := dataMap(p.Data)
	if !ok {
		return lines
	}
	facets, ok := dataMap(root["facets"])
	if !ok {
		return lines
	}
	for _, dimension := range []string{"tag", "kind", "status", "folder", "trust", "fresh"} {
		raw, ok := facets[dimension].([]any)
		if !ok {
			continue
		}
		for _, item := range raw {
			entry, ok := item.(map[string]any)
			if !ok {
				continue
			}
			value := agentScalarValue(entry["value"])
			count := agentScalarValue(entry["count"])
			if value == "" || count == "" {
				continue
			}
			lines = append(lines, fmt.Sprintf("facets.%s.%s=%s", dimension, value, count))
		}
	}
	return lines
}

// appendSearchShowAgentLines 输出 search show 详情卡的稳定 key=value 字段。
func appendSearchShowAgentLines(lines []string, p domain.Projection) []string {
	if p.Command != "search.show" {
		return lines
	}
	root, ok := dataMap(p.Data)
	if !ok {
		return lines
	}
	for _, field := range []agentListField{{"path", []string{"path"}}, {"note_id", []string{"note_id"}}, {"title", []string{"title"}}, {"kind", []string{"kind"}}, {"status", []string{"status"}}, {"updated_at", []string{"updated_at"}}} {
		value := firstDataPathString(root, field.Paths...)
		if value != "" {
			lines = append(lines, "detail."+field.Key+"="+quoteAgentValue(value))
		}
	}
	if trust, ok := dataMap(root["trust"]); ok {
		for _, field := range []agentListField{{"tier", []string{"tier"}}, {"generated_by", []string{"generated_by"}}, {"generated_at", []string{"generated_at"}}, {"verified_at_latest", []string{"verified_at_latest"}}, {"latest_human_by", []string{"latest_human_by"}}, {"latest_human_at", []string{"latest_human_at"}}, {"stale_after", []string{"stale_after"}}} {
			value := firstDataPathString(trust, field.Paths...)
			if value != "" {
				lines = append(lines, "detail.trust_"+field.Key+"="+quoteAgentValue(value))
			}
		}
	}
	if fresh := firstDataPathString(root, "fresh"); fresh != "" {
		lines = append(lines, "detail.fresh="+quoteAgentValue(fresh))
	}
	if snippet := firstDataPathString(root, "snippet"); snippet != "" {
		lines = append(lines, "detail.snippet="+quoteAgentValue(snippet))
	}
	if links, ok := dataMap(root["links"]); ok {
		for _, field := range []agentListField{{"links_out", []string{"outgoing"}}, {"links_in", []string{"incoming"}}} {
			value := firstDataPathString(links, field.Paths...)
			if value != "" {
				lines = append(lines, "detail."+field.Key+"="+quoteAgentValue(value))
			}
		}
	}
	return lines
}

// appendBrowseAgentLines 输出 browse 视图的稳定 key=value 字段。
func appendBrowseAgentLines(lines []string, p domain.Projection) []string {
	if p.Command != "browse" {
		return lines
	}
	root, ok := dataMap(p.Data)
	if !ok {
		return lines
	}
	if path := firstDataPathString(root, "path"); path != "" {
		lines = append(lines, "detail.path="+quoteAgentValue(path))
	}
	lines = appendAgentIndexedMaps(lines, "subfolder", dataListMaps(root, "subfolders"), -1, []agentListField{
		{"path", []string{"path"}}, {"notes", []string{"note_count"}},
	})
	return appendAgentIndexedMaps(lines, "note", dataListMaps(root, "items"), 10, []agentListField{
		{"path", []string{"path"}}, {"title", []string{"title"}}, {"kind", []string{"kind"}}, {"updated_at", []string{"updated_at"}}, {"trust", []string{"trust"}}, {"fresh", []string{"fresh"}},
	})
}

func appendLearningProjectAgentLines(lines []string, p domain.Projection) []string {
	data, ok := p.Data.(map[string]any)
	if !ok {
		return lines
	}
	learning, ok := dataMap(data["learning_project"])
	if !ok {
		return lines
	}
	lines = appendAgentFields(lines, "learning.", learning, []agentListField{
		{"project", []string{"project"}},
		{"subproject", []string{"subproject"}},
		{"preset", []string{"preset"}},
		{"workspace_path", []string{"workspace.workspace_path"}},
		{"workspace_title", []string{"workspace.title"}},
		{"workspace_status", []string{"workspace.status"}},
	})
	lines = appendAgentScalarListLines(lines, "learning.column", learning["columns"])
	lines = appendAgentScalarListLines(lines, "learning.starter_note", learning["starter_notes"])
	return appendAgentScalarListLines(lines, "learning.starter_item", learning["starter_items"])
}

func appendAgentScalarListLines(lines []string, prefix string, value any) []string {
	items := agentScalarList(value)
	limit := len(items)
	if limit > 10 {
		limit = 10
	}
	for i, item := range items[:limit] {
		if item == "" {
			continue
		}
		lines = append(lines, fmt.Sprintf("%s.%d=%s", prefix, i+1, quoteAgentValue(item)))
	}
	return lines
}

func agentScalarList(value any) []string {
	if value == nil {
		return nil
	}
	payload, err := json.Marshal(value)
	if err != nil {
		return nil
	}
	var raw []any
	if err := json.Unmarshal(payload, &raw); err != nil {
		return nil
	}
	items := make([]string, 0, len(raw))
	for _, item := range raw {
		items = append(items, agentScalarValue(item))
	}
	return items
}

func dataMap(value any) (map[string]any, bool) {
	if value == nil {
		return nil, false
	}
	payload, err := json.Marshal(value)
	if err != nil {
		return nil, false
	}
	var out map[string]any
	if err := json.Unmarshal(payload, &out); err != nil {
		return nil, false
	}
	return out, true
}

func firstDataPathString(item map[string]any, paths ...string) string {
	for _, path := range paths {
		value := dataPathString(item, path)
		if value != "" {
			return value
		}
	}
	return ""
}

func agentScalarValue(value any) string {
	switch typed := value.(type) {
	case nil:
		return ""
	case string:
		return typed
	case []any:
		items := make([]string, 0, len(typed))
		for _, item := range typed {
			if value := agentScalarValue(item); value != "" {
				items = append(items, value)
			}
		}
		return strings.Join(items, ",")
	case bool:
		return fmt.Sprint(typed)
	case float64:
		return fmt.Sprint(typed)
	default:
		payload, err := json.Marshal(typed)
		if err != nil {
			return fmt.Sprint(typed)
		}
		return string(payload)
	}
}

func quoteAgentValue(value string) string {
	if strings.ContainsAny(value, " \t\n\"") {
		b, _ := json.Marshal(value)
		quoted := strings.ReplaceAll(string(b), "\\u003c", "<")
		quoted = strings.ReplaceAll(quoted, "\\u003e", ">")
		quoted = strings.ReplaceAll(quoted, "\\u0026", "&")
		return quoted
	}
	return value
}

var compileAgentVaultFlagPattern = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`--vault\s+("[^"]+"|'[^']+'|\S+)`)
})

func agentActionCommand(command, action string) string {
	if strings.HasPrefix(command, "project.") {
		return compileAgentVaultFlagPattern().ReplaceAllString(action, "--vault <vault>")
	}
	return action
}
