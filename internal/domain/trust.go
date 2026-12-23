package domain

import (
	"bytes"
	"fmt"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
)

const (
	TrustTierUnverified = "unverified"
	TrustTierMachine    = "machine"
	TrustTierHuman      = "human"
	FreshnessFresh      = "fresh"
	FreshnessStale      = "stale"
	ActorPrefixHuman    = "human:"
)

type TrustActorEvent struct {
	By   string `json:"by"`
	At   string `json:"at"`
	Note string `json:"note,omitempty"`
}

type TrustSignals struct {
	Generated    TrustActorEvent   `json:"generated,omitempty"`
	HasGenerated bool              `json:"has_generated,omitempty"`
	Verified     []TrustActorEvent `json:"verified,omitempty"`
	StaleAfter   string            `json:"stale_after,omitempty"`
}

func (t TrustSignals) IsZero() bool {
	return !t.HasGenerated && len(t.Verified) == 0 && strings.TrimSpace(t.StaleAfter) == ""
}

type TrustFieldError struct{ Field, Value, Reason string }

func (e *TrustFieldError) Error() string {
	return fmt.Sprintf("invalid trust field %s=%q: %s", e.Field, e.Value, e.Reason)
}

func IsHumanActor(actor string) bool {
	return strings.HasPrefix(strings.TrimSpace(actor), ActorPrefixHuman)
}

func ValidateTrustTimestamp(field, value string) error {
	value = strings.TrimSpace(value)
	if value == "" {
		return &TrustFieldError{field, value, "timestamp is empty"}
	}
	if _, err := time.Parse(time.RFC3339, value); err != nil {
		return &TrustFieldError{field, value, "expected ISO8601 with UTC offset (RFC3339)"}
	}
	return nil
}

func ParseTrustSignals(content []byte) (TrustSignals, error) {
	var signals TrustSignals
	raw, _, ok := splitTrustFrontmatter(content)
	if !ok {
		return signals, nil
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return signals, &TrustFieldError{"frontmatter", "", err.Error()}
	}
	root := &doc
	if doc.Kind == yaml.DocumentNode && len(doc.Content) > 0 {
		root = doc.Content[0]
	}
	if root.Kind != yaml.MappingNode {
		return signals, nil
	}
	for i := 0; i+1 < len(root.Content); i += 2 {
		val := root.Content[i+1]
		switch root.Content[i].Value {
		case "generated":
			if ev, hasBy, hasAt := trustEventFromMapping(val); hasBy || hasAt {
				signals.HasGenerated, signals.Generated = true, ev
			}
		case "verified":
			events, err := trustEventsFromNode(val)
			if err != nil {
				return signals, err
			}
			signals.Verified = append(signals.Verified, events...)
		case "stale_after":
			if val.Kind == yaml.ScalarNode && strings.TrimSpace(val.Value) != "" {
				if err := ValidateTrustTimestamp("stale_after", val.Value); err != nil {
					return signals, err
				}
				signals.StaleAfter = strings.TrimSpace(val.Value)
			}
		}
	}
	return signals, nil
}

func TrustTierOf(signals *TrustSignals) string {
	if signals == nil || len(signals.Verified) == 0 {
		return TrustTierUnverified
	}
	for _, ev := range signals.Verified {
		if IsHumanActor(ev.By) {
			return TrustTierHuman
		}
	}
	return TrustTierMachine
}

func FreshnessOf(signals *TrustSignals, now time.Time) string {
	if signals == nil || strings.TrimSpace(signals.StaleAfter) == "" {
		return FreshnessFresh
	}
	parsed, err := time.Parse(time.RFC3339, strings.TrimSpace(signals.StaleAfter))
	if err == nil && !now.Before(parsed) {
		return FreshnessStale
	}
	return FreshnessFresh
}

func (signals TrustSignals) LatestVerifiedAt() string {
	ev, ok := signals.latestVerified(false)
	if !ok {
		return ""
	}
	return strings.TrimSpace(ev.At)
}

func (signals TrustSignals) LatestHumanVerified() (TrustActorEvent, bool) {
	return signals.latestVerified(true)
}

func (signals TrustSignals) latestVerified(humanOnly bool) (TrustActorEvent, bool) {
	var best TrustActorEvent
	var bestTime time.Time
	found := false
	for _, ev := range signals.Verified {
		if humanOnly && !IsHumanActor(ev.By) {
			continue
		}
		if parsed, err := time.Parse(time.RFC3339, strings.TrimSpace(ev.At)); err == nil && (!found || parsed.After(bestTime)) {
			best, bestTime, found = ev, parsed, true
		}
	}
	return best, found
}

func (signals TrustSignals) FindVerifiedEventSameDay(actor string, now time.Time) (TrustActorEvent, bool) {
	actor, day := strings.TrimSpace(actor), now.UTC().Format("2006-01-02")
	for _, ev := range signals.Verified {
		if strings.TrimSpace(ev.By) == actor {
			if parsed, err := time.Parse(time.RFC3339, strings.TrimSpace(ev.At)); err == nil && parsed.UTC().Format("2006-01-02") == day {
				return ev, true
			}
		}
	}
	return TrustActorEvent{}, false
}

func AppendTrustVerifiedEvent(content []byte, event TrustActorEvent) ([]byte, error) {
	if strings.TrimSpace(event.By) == "" {
		return nil, &TrustFieldError{"verified[].by", event.By, "actor is empty"}
	}
	if err := ValidateTrustTimestamp("verified[].at", event.At); err != nil {
		return nil, err
	}
	return patchTrustSignals(content, func(root *yaml.Node) {
		entry := trustEventMappingNode(event)
		for i := 0; i+1 < len(root.Content); i += 2 {
			if root.Content[i].Value != "verified" {
				continue
			}
			val := root.Content[i+1]
			switch val.Kind {
			case yaml.SequenceNode:
				val.Content = append(val.Content, entry)
			case yaml.MappingNode:
				root.Content[i+1] = &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq", Content: []*yaml.Node{val, entry}}
			default:
				root.Content[i+1] = &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq", Content: []*yaml.Node{entry}}
			}
			return
		}
		root.Content = append(root.Content, strNode("verified"), &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq", Content: []*yaml.Node{entry}})
	})
}

func EnsureTrustGenerated(content []byte, by, at, staleAfter string) ([]byte, bool, error) {
	signals, err := ParseTrustSignals(content)
	if err != nil {
		return nil, false, err
	}
	needGen := !signals.HasGenerated && strings.TrimSpace(by) != ""
	needStale := strings.TrimSpace(signals.StaleAfter) == "" && strings.TrimSpace(staleAfter) != ""
	if !needGen && !needStale {
		return content, false, nil
	}
	if needGen {
		if err := ValidateTrustTimestamp("generated.at", at); err != nil {
			return nil, false, err
		}
	}
	if needStale {
		if err := ValidateTrustTimestamp("stale_after", staleAfter); err != nil {
			return nil, false, err
		}
	}
	updated, err := patchTrustSignals(content, func(root *yaml.Node) {
		if needGen {
			setRootMappingValue(root, "generated", trustEventMappingNode(TrustActorEvent{By: by, At: at}))
		}
		if needStale {
			setRootMappingValue(root, "stale_after", strNode(staleAfter))
		}
	})
	return updated, err == nil, err
}

func strNode(v string) *yaml.Node { return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: v} }

func setRootMappingValue(root *yaml.Node, key string, value *yaml.Node) {
	for i := 0; i+1 < len(root.Content); i += 2 {
		if root.Content[i].Value == key {
			root.Content[i+1] = value
			return
		}
	}
	root.Content = append(root.Content, strNode(key), value)
}

func trustEventMappingNode(ev TrustActorEvent) *yaml.Node {
	n := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map", Content: []*yaml.Node{strNode("by"), strNode(ev.By), strNode("at"), strNode(ev.At)}}
	if note := strings.TrimSpace(ev.Note); note != "" {
		n.Content = append(n.Content, strNode("note"), strNode(note))
	}
	return n
}

func patchTrustSignals(content []byte, patch func(root *yaml.Node)) ([]byte, error) {
	raw, bodyStart, ok := splitTrustFrontmatter(content)
	var root *yaml.Node
	if ok {
		var doc yaml.Node
		if err := yaml.Unmarshal(raw, &doc); err != nil {
			return nil, &TrustFieldError{"frontmatter", "", err.Error()}
		}
		if doc.Kind == yaml.DocumentNode && len(doc.Content) > 0 {
			root = doc.Content[0]
		}
	}
	if root == nil || root.Kind != yaml.MappingNode {
		root = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	}
	patch(root)
	var rendered bytes.Buffer
	enc := yaml.NewEncoder(&rendered)
	enc.SetIndent(2)
	if err := enc.Encode(root); err != nil {
		return nil, err
	}
	if err := enc.Close(); err != nil {
		return nil, err
	}
	fm := strings.TrimRight(rendered.String(), "\n")
	if fm == "" {
		fm = "{}"
	}
	var out bytes.Buffer
	out.WriteString("---\n" + fm + "\n---\n")
	if ok {
		out.Write(content[bodyStart:])
	}
	return out.Bytes(), nil
}

func splitTrustFrontmatter(content []byte) ([]byte, int, bool) {
	if !bytes.HasPrefix(content, []byte("---\n")) && !bytes.HasPrefix(content, []byte("---\r\n")) {
		return nil, 0, false
	}
	lines := bytes.SplitAfter(content, []byte("\n"))
	offset := len(lines[0])
	for i := 1; i < len(lines); i++ {
		if bytes.Equal(bytes.TrimSpace(lines[i]), []byte("---")) {
			return content[:offset], offset + len(lines[i]), true
		}
		offset += len(lines[i])
	}
	return nil, 0, false
}

func trustEventFromMapping(node *yaml.Node) (TrustActorEvent, bool, bool) {
	var ev TrustActorEvent
	if node == nil || node.Kind != yaml.MappingNode {
		return ev, false, false
	}
	var hasBy, hasAt bool
	for i := 0; i+1 < len(node.Content); i += 2 {
		v := strings.TrimSpace(node.Content[i+1].Value)
		switch node.Content[i].Value {
		case "by":
			ev.By, hasBy = v, v != ""
		case "at":
			ev.At, hasAt = v, v != ""
		case "note":
			ev.Note = v
		}
	}
	return ev, hasBy, hasAt
}

func trustEventsFromNode(node *yaml.Node) ([]TrustActorEvent, error) {
	if node == nil {
		return nil, nil
	}
	var items []*yaml.Node
	switch node.Kind {
	case yaml.SequenceNode:
		items = node.Content
	case yaml.MappingNode:
		items = []*yaml.Node{node}
	}
	events := make([]TrustActorEvent, 0, len(items))
	for i, item := range items {
		ev, hasBy, hasAt := trustEventFromMapping(item)
		if !hasBy && !hasAt {
			continue
		}
		if hasAt {
			if err := ValidateTrustTimestamp(fmt.Sprintf("verified[%d].at", i), ev.At); err != nil {
				return nil, err
			}
		}
		events = append(events, ev)
	}
	return events, nil
}
