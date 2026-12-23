package schema

import "sync"

type M = map[string]any

const (
	actionV1               = "pinax.action.v1"
	projectionWarningV1    = "pinax.projection_warning.v1"
	capabilityDefinitionV1 = "pinax.capability_definition.v1"
	transportBindingV1     = "pinax.transport_binding.v1"
	manifestCapabilityV1   = "pinax.manifest_capability.v1"
	recoveryContractV1     = "pinax.recovery_contract.v1"
	ownerActionV1          = "pinax.owner_action.v1"
)

var getDefaultRegistry = sync.OnceValue(func() *Registry {
	r, err := New(defaultDefinitions()...)
	if err != nil {
		panic(err)
	}
	return r
})

func defaultDefinitions() []Definition {
	out := coreDefinitions()
	out = append(out, mcpRequestDefinitions()...)
	out = append(out, readerDefinitions()...)
	out = append(out, writerDefinitions()...)
	return out
}

func coreDefinitions() []Definition {
	errObj := obj(M{"code": str(), "message": str(), "hint": str()}, "code", "message")
	capProps := M{
		"id": str(), "command": str(), "release_core": bv(), "readonly": bv(), "body_allowed": bv(),
		"approval_required": bv(), "snapshot_required": bv(), "ui_group": str(), "body_exposure_default": str(),
		"write_gate": str(), "copy_command": str(), "local_only_reason": str(),
		"execution_location": en("vault_owner", "remote_service", "client_local"),
		"write_strategy":     en("readonly", "dry_run_then_apply", "proposal_then_apply", "snapshot_then_apply"),
		"recovery":           ref(recoveryContractV1), "owner_action": ref(ownerActionV1),
		"request_schema": str(), "response_schema": str(), "errors": sa(),
		"stability": en("experimental", "preview", "stable", "deprecated", "legacy"),
	}
	manifestCapProps := cloneValue(capProps).(M)
	manifestCapProps["declared_surfaces"] = sa()
	manifestCapProps["available_surfaces"] = sa()
	manifestCapProps["bindings"] = arr(ref(transportBindingV1))
	capReq := []string{"id", "command", "release_core", "readonly", "body_allowed", "approval_required", "snapshot_required", "request_schema", "response_schema", "stability"}
	return []Definition{
		def(actionV1, obj(M{"name": str(), "command": str()}, "name", "command")),
		def(ErrorV1, errObj),
		def(projectionWarningV1, errObj),
		def(ProjectionV1, obj(M{"spec_version": str(), "mode": str(), "command": str(), "status": str(), "summary": str(), "facts": strMap(), "actions": arr(ref(actionV1)), "evidence": sa(), "data": M{"description": "Capability-specific bounded payload."}, "warnings": arr(ref(projectionWarningV1)), "error": ref(ErrorV1)}, "spec_version", "mode", "command", "status")),
		def(ReadinessV1, obj(M{"status": en("ready", "degraded", "blocked", "not_configured", "not_applicable"), "maturity": en("exploratory", "first-support", "mature"), "blockers": sa(), "next_actions": sa(), "evidence_refs": sa()}, "status", "maturity")),
		def(ConnectionReadinessV1, obj(M{"schema_version": cs(ConnectionReadinessV1), "overall": ref(ReadinessV1), "layers": obj(M{"contract": ref(ReadinessV1), "transport": ref(ReadinessV1), "auth": ref(ReadinessV1), "owner": ref(ReadinessV1), "mutation_recovery": ref(ReadinessV1), "production": ref(ReadinessV1)}, "contract", "transport", "auth", "owner", "mutation_recovery", "production")}, "schema_version", "overall", "layers")),
		def(recoveryContractV1, obj(M{"identity_required": bv(), "status_command": str(), "reconcile_command": str()})),
		def(ownerActionV1, obj(M{"execution_location": en("vault_owner", "remote_service", "client_local"), "command": str(), "reason": str()}, "execution_location", "command")),
		def(capabilityDefinitionV1, obj(capProps, capReq...)),
		def(transportBindingV1, obj(M{"id": str(), "capability_id": str(), "transport": en("cli", "rest", "rpc", "mcp_tool", "mcp_resource", "dashboard"), "availability": en("available", "planned", "blocked", "future_owner"), "backing_ref": str(), "method": str(), "path": str(), "protocol_name": str(), "readonly": bv(), "write_gate": str(), "execution_location": en("vault_owner", "remote_service", "client_local"), "request_schema": str(), "response_schema": str(), "blockers": sa(), "readiness": ref(ReadinessV1)}, "id", "capability_id", "transport", "availability", "readonly", "request_schema", "response_schema")),
		def(manifestCapabilityV1, obj(manifestCapProps, capReq...)),
		def(TransportManifestV1, obj(M{"schema_version": cs(TransportManifestV1), "digest": strPat("^sha256:[0-9a-f]{64}$"), "capabilities": arr(ref(manifestCapabilityV1))}, "schema_version", "digest", "capabilities")),
		def(OperationV1, obj(M{"schema_version": cs(OperationV1), "operation_id": str(), "capability_id": str(), "binding_id": str(), "idempotency_key": str(), "request_digest": str(), "status": en("accepted", "applying", "succeeded", "failed", "reconcile_required"), "retryable": bv(), "replay_safe": bv(), "reconcile_required": bv(), "required_action": str(), "result": M{"description": "Bounded operation result."}, "receipt": M{"description": "Bounded recovery receipt."}, "receipt_ref": str(), "resource_ref": str(), "revision_before": str(), "revision_after": str(), "error": ref(ErrorV1), "created_at": dt(), "updated_at": dt(), "accepted_at": dt(), "applying_at": dt(), "completed_at": dt()}, "schema_version", "operation_id", "capability_id", "binding_id", "status", "retryable", "replay_safe", "reconcile_required", "created_at", "updated_at", "accepted_at")),
		def(MCPToolResultV1, obj(M{"schema_version": cs(MCPToolResultV1), "status": str(), "summary": str(), "command": str(), "data": openObj()}, "schema_version", "status", "summary", "data")),
		def(TransportManifestReq, obj(nil)),
		def(ConnectionReadinessReq, obj(nil)),
	}
}

func mcpRequestDefinitions() []Definition {
	brain := M{"question": str(), "task": str(), "body_exposure": en("bounded_projection", "full", "none")}
	note := M{"note_ref": str(), "note_id": str(), "path": str(), "display": en("card", "metadata", "body")}
	ws := M{"type": "string", "default": "default"}
	return []Definition{
		req("pinax.note.search.request.v1", M{"query": str()}, "query"),
		req("pinax.agent_brain.context_bundle.request.v1", brain),
		req("pinax.agent_brain.answer.request.v1", brain),
		req("pinax.agent_brain.sources.request.v1", brain),
		req("pinax.agent_brain.maintenance_plan.request.v1", brain),
		req("pinax.query.run.request.v1", M{"sql": str()}, "sql"),
		req("pinax.database_view.show.request.v1", M{"name": str()}, "name"),
		req("pinax.database_view.render.request.v1", M{"name": str()}, "name"),
		req("pinax.note.read.request.v1", note),
		req("pinax.note.links.request.v1", note),
		req("pinax.note.backlinks.request.v1", note),
		req("pinax.note.context.request.v1", note),
		req("pinax.graph.summary.request.v1", nil),
		req("pinax.project_board.show.request.v1", M{"project": str(), "slug": str()}),
		req("pinax.task.adopt_plan.request.v1", M{"item_id": str(), "item": str()}),
		req("pinax.organize.plan.request.v1", M{"note_refs": arrRange(1, 100, strLen(1, 512))}),
		req("pinax.version.snapshot_plan.request.v1", nil),
		req("pinax.agent.context.request.v1", M{"workspace": ws, "entities": sa()}),
		req("pinax.agent.memory.recall.request.v1", M{"workspace": ws, "kinds": sa()}),
		req("pinax.agent.handoff.read.request.v1", M{"workspace": ws}),
		req("pinax.agent.note_proposals.request.v1alpha1", M{
			"proposal_id": strLen(1, 128),
			"status":      en("approval_required", "applying", "rejecting", "reconcile_required", "auto_applied", "approved", "rejected"),
			"kind":        en("inbox_capture", "journal_append", "note_draft", "note_edit"),
			"limit":       intRange(1, 50), "cursor": strMax(2048),
		}),
		req("pinax.render_note.request.v1alpha1", M{
			"note_ref": strLen(1, 512), "display": M{"type": "string", "enum": []any{"card", "context", "body"}}, "resolved_revision": strMax(128),
		}, "note_ref"),
		req("pinax.sync.logs.status.request.v1", M{"run_id": str()}, "run_id"),
	}
}

func def(id string, doc M) Definition            { return Definition{ID: id, Schema: doc} }
func define(id string, doc M) Definition         { return def(id, doc) }
func closedObject(p M, r ...string) M            { return obj(p, r...) }
func stringValue() M                             { return str() }
func refValue(id string) M                       { return ref(id) }
func constString(v string) M                     { return cs(v) }
func req(id string, p M, r ...string) Definition { return def(id, obj(p, r...)) }
func openObj() M                                 { return M{"type": "object", "additionalProperties": true} }
func strMap() M                                  { return M{"type": "object", "additionalProperties": str()} }
func str() M                                     { return M{"type": "string"} }
func strMax(max int) M                           { return M{"type": "string", "maxLength": max} }
func strLen(min, max int) M                      { return M{"type": "string", "minLength": min, "maxLength": max} }
func strPat(pat string) M                        { return M{"type": "string", "pattern": pat} }
func dt() M                                      { return M{"type": "string", "format": "date-time"} }
func bv() M                                      { return M{"type": "boolean"} }
func intMin(min int) M                           { return M{"type": "integer", "minimum": min} }
func intRange(min, max int) M                    { return M{"type": "integer", "minimum": min, "maximum": max} }
func en(vals ...string) M                        { return M{"type": "string", "enum": append([]string(nil), vals...)} }
func cs(v string) M                              { return M{"type": "string", "const": v} }
func ci(v int) M                                 { return M{"type": "integer", "const": v} }
func arr(items M) M                              { return M{"type": "array", "items": items} }
func arrMax(max int, items M) M                  { return M{"type": "array", "maxItems": max, "items": items} }
func arrRange(min, max int, items M) M {
	return M{"type": "array", "minItems": min, "maxItems": max, "items": items}
}
func sa() M           { return arr(str()) }
func ref(id string) M { return M{"$ref": Ref(id)} }
func dateStr() M      { return strPat("^[0-9]{4}-[0-9]{2}-[0-9]{2}$") }
func opID() M {
	return M{"type": "string", "minLength": 1, "maxLength": 128, "pattern": "^[A-Za-z0-9][A-Za-z0-9._:-]*$"}
}

func obj(props M, required ...string) M {
	if props == nil {
		props = M{}
	}
	doc := M{"type": "object", "properties": cloneValue(props), "additionalProperties": false}
	if len(required) > 0 {
		doc["required"] = append([]string(nil), required...)
	}
	return doc
}
