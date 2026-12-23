package app

import (
	"sort"

	"github.com/yeisme/pinax/internal/domain"
)

const (
	ConnectionReadinessSchemaV1    = "pinax.connection_readiness.v1"
	ReadinessLayerContract         = "contract"
	ReadinessLayerTransport        = "transport"
	ReadinessLayerAuth             = "auth"
	ReadinessLayerOwner            = "owner"
	ReadinessLayerMutationRecovery = "mutation_recovery"
	ReadinessLayerProduction       = "production"
)

var (
	requiredReadinessLayers    = []string{ReadinessLayerContract, ReadinessLayerTransport, ReadinessLayerAuth, ReadinessLayerOwner, ReadinessLayerMutationRecovery, ReadinessLayerProduction}
	WorkbenchProjectionActions = []string{"resume_card.read", "binding.status.read", "checkpoint.propose"}
	WorkbenchProjectionErrors  = []string{"binding_not_found", "binding_disabled", "binding_invalid", "validation_failed"}
)

type Readiness struct {
	Status       string   `json:"status"`
	Maturity     string   `json:"maturity"`
	Blockers     []string `json:"blockers"`
	NextActions  []string `json:"next_actions"`
	EvidenceRefs []string `json:"evidence_refs"`
}
type ConnectionReadiness struct {
	SchemaVersion string               `json:"schema_version"`
	Overall       Readiness            `json:"overall"`
	Layers        map[string]Readiness `json:"layers"`
}
type ConnectionReadinessOptions struct {
	Mode, Transport, AuthMode, ProductionStatus string
	OwnerAvailable, MutationRecoveryReady       bool
}

func BuildConnectionReadiness(o ConnectionReadinessOptions) ConnectionReadiness {
	trEv := map[string]struct{ mat, ev string }{
		"embedded": {"mature", "application_service_embedded"}, "stdio": {"first-support", "mcp_stdio_lifecycle"},
		"loopback-http": {"first-support", "loopback_listener"}, "https": {"first-support", "https_owner_endpoint"},
	}
	tr := layer("blocked", "exploratory", []string{"transport_unknown"}, []string{"Select embedded, stdio, loopback-http, or https transport"}, nil)
	if info, ok := trEv[o.Transport]; ok {
		tr = layer("ready", info.mat, nil, nil, []string{info.ev})
	}
	local := o.Transport == "embedded" || o.Transport == "stdio"
	var auth, mut, owner, prod Readiness
	switch {
	case local:
		auth = layer("not_applicable", "mature", nil, nil, []string{"local_process_boundary"})
	case o.AuthMode == "none" || o.AuthMode == "temp" || o.AuthMode == "temp-token" || o.AuthMode == "token-store":
		auth = layer("ready", "first-support", nil, nil, []string{"auth_middleware"})
	case o.AuthMode == "" || o.AuthMode == "unset":
		auth = layer("not_configured", "exploratory", []string{"auth_not_configured"}, []string{"Configure the owner authentication mode"}, nil)
	default:
		auth = layer("blocked", "exploratory", []string{"auth_mode_unknown"}, []string{"Use temp, token-store, or explicit loopback no-auth mode"}, nil)
	}
	if o.OwnerAvailable {
		owner = layer("ready", "first-support", nil, nil, []string{"application_service_backing"})
	} else {
		owner = layer("blocked", "exploratory", []string{"owner_unavailable"}, []string{"Start or configure the Pinax owner application service"}, nil)
	}
	switch {
	case local:
		mut = layer("not_applicable", "exploratory", nil, nil, []string{"no_remote_mutation_transport"})
	case o.MutationRecoveryReady:
		mut = layer("ready", "first-support", nil, nil, []string{"operation_ledger", "idempotency_binding", "reconcile"})
	default:
		mut = layer("blocked", "exploratory", []string{"operation_ledger_not_configured"}, []string{"Use only readonly remote calls until operation recovery is available"}, []string{"remote_write_routes_registered"})
	}
	switch o.ProductionStatus {
	case "ready", "degraded", "blocked", "not_configured", "not_applicable":
		prod = layer(o.ProductionStatus, "exploratory", nil, nil, []string{"owner_reported_production_status"})
	case "":
		if o.Mode == "local-vault" || o.Mode == "" {
			prod = layer("not_applicable", "exploratory", nil, nil, []string{"local_owner_only"})
		} else {
			prod = layer("not_configured", "exploratory", []string{"production_evidence_not_configured"}, []string{"Require owner-provided deployment, backup, monitoring and operations evidence"}, nil)
		}
	default:
		prod = layer("blocked", "exploratory", []string{"production_status_unknown"}, []string{"Use a stable production readiness status"}, nil)
	}
	layers := map[string]Readiness{
		ReadinessLayerContract:  layer("ready", "first-support", nil, nil, []string{"transport_manifest", "openapi_3_1", "projection_v1"}),
		ReadinessLayerTransport: tr, ReadinessLayerAuth: auth, ReadinessLayerOwner: owner, ReadinessLayerMutationRecovery: mut, ReadinessLayerProduction: prod,
	}
	return ConnectionReadiness{SchemaVersion: ConnectionReadinessSchemaV1, Overall: SummarizeConnectionReadiness(layers), Layers: layers}
}
func ConnectionReadinessProjection(o ConnectionReadinessOptions) domain.Projection {
	return ConnectionReadinessValueProjection(BuildConnectionReadiness(o))
}
func ConnectionReadinessValueProjection(r ConnectionReadiness) domain.Projection {
	p, _ := okProj("connection.readiness", "Pinax connection readiness is reported by independent layers.", map[string]any{"readiness": r},
		"schema_version", r.SchemaVersion, "overall_status", r.Overall.Status, "overall_maturity", r.Overall.Maturity,
		"lifecycle_exit", "stdin_eof_drain_exit", "lifecycle_restart_projection", "vault_state_consistent", "lifecycle_remote_writes", "gateway_approval_only")
	for _, name := range requiredReadinessLayers {
		p.Facts[name+"_status"], p.Facts[name+"_maturity"] = r.Layers[name].Status, r.Layers[name].Maturity
	}
	return p
}
func SummarizeConnectionReadiness(layers map[string]Readiness) Readiness {
	overall := layer("ready", "mature", nil, nil, nil)
	critical := map[string]bool{ReadinessLayerContract: true, ReadinessLayerTransport: true, ReadinessLayerAuth: true, ReadinessLayerOwner: true}
	for _, name := range requiredReadinessLayers {
		v, ok := layers[name]
		if !ok {
			overall.Status, overall.Blockers = "blocked", append(overall.Blockers, "missing_layer:"+name)
			continue
		}
		if v.Maturity == "exploratory" || (v.Maturity == "first-support" && overall.Maturity == "mature") {
			overall.Maturity = v.Maturity
		}
		switch v.Status {
		case "ready", "not_applicable":
		case "degraded":
			if overall.Status == "ready" {
				overall.Status = "degraded"
			}
		case "not_configured":
			if name != ReadinessLayerProduction && overall.Status == "ready" {
				overall.Status = "degraded"
			}
		default:
			if v.Status != "blocked" {
				overall.Blockers = append(overall.Blockers, "unknown_status:"+name+":"+v.Status)
			}
			if critical[name] {
				overall.Status = "blocked"
			} else if overall.Status == "ready" {
				overall.Status = "degraded"
			}
		}
		overall.Blockers, overall.NextActions, overall.EvidenceRefs = append(overall.Blockers, v.Blockers...), append(overall.NextActions, v.NextActions...), append(overall.EvidenceRefs, v.EvidenceRefs...)
	}
	overall.Blockers, overall.NextActions, overall.EvidenceRefs = sortedUniqueReadiness(overall.Blockers), sortedUniqueReadiness(overall.NextActions), sortedUniqueReadiness(overall.EvidenceRefs)
	return overall
}
func layer(status, maturity string, blockers, actions, evidence []string) Readiness {
	return Readiness{Status: status, Maturity: maturity, Blockers: append([]string{}, blockers...), NextActions: append([]string{}, actions...), EvidenceRefs: append([]string{}, evidence...)}
}
func sortedUniqueReadiness(values []string) []string {
	seen, out := make(map[string]bool, len(values)), make([]string, 0, len(values))
	for _, v := range values {
		if v != "" && !seen[v] {
			seen[v], out = true, append(out, v)
		}
	}
	sort.Strings(out)
	return out
}
