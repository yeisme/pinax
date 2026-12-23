package render

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	goldmarkast "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
)

const (
	ReaderPageMaxTextBytes = 256 * 1024
	ReaderPageMaxNodes     = 512
	ReaderSourceMaxBytes   = 8 * 1024 * 1024
	ReaderTotalMaxNodes    = 65536
	ReaderOutlinePageSize  = 512
)

type ReaderDocumentNode struct {
	Type             string               `json:"type"`
	Anchor           string               `json:"anchor"`
	Text             string               `json:"text,omitempty"`
	Children         []ReaderDocumentNode `json:"children,omitempty"`
	Ref              string               `json:"ref,omitempty"`
	Language         string               `json:"language,omitempty"`
	InferredLanguage string               `json:"inferred_language,omitempty"`
	SpanStart        *int                 `json:"span_start,omitempty"`
	SpanEnd          *int                 `json:"span_end,omitempty"`
	SpanHeaderIndex  *int                 `json:"span_header_index,omitempty"`
	Alt              string               `json:"alt,omitempty"`
	BlockAnchor      string               `json:"block_anchor,omitempty"`
	FragmentIndex    int                  `json:"fragment_index,omitempty"`
	LastFragment     bool                 `json:"last_fragment,omitempty"`
	OriginalType     string               `json:"original_type,omitempty"`
	Header           []string             `json:"header,omitempty"`
	Tokens           [][2]int             `json:"-"`
	Fence            string               `json:"fence,omitempty"`
	Payload          any                  `json:"payload,omitempty"`
	ErrorCode        string               `json:"error_code,omitempty"`
	NextAction       string               `json:"next_action,omitempty"`
	payloadBytes     int                  `json:"-"`
}

type ReaderOutlineEntry struct {
	Anchor        string   `json:"anchor"`
	Title         string   `json:"title"`
	Level         int      `json:"level"`
	PositionRatio *float64 `json:"position_ratio,omitempty"`
}

type ReaderDocument struct {
	Blocks      []ReaderDocumentNode
	Outline     []ReaderOutlineEntry
	AnchorIndex map[string]int
	BlockRefs   map[string]string
	NodeCount   int
	TextBytes   int
	Warnings    []string
}

type ReaderPagePosition struct {
	BlockIndex    int
	Path          string
	DroppedBlocks int
}

type resumeState struct {
	children []int
	byteOff  int
	refIdx   int
	frag     int
}

func (s resumeState) fresh() bool {
	return len(s.children) == 0 && s.byteOff == 0 && s.refIdx == 0 && s.frag == 0
}

func (s resumeState) serialize() string {
	parts := make([]string, len(s.children))
	for i, c := range s.children {
		parts[i] = strconv.Itoa(c)
	}
	return fmt.Sprintf("%s:%d:%d:%d", strings.Join(parts, "."), s.byteOff, s.refIdx, s.frag)
}

func parseResume(path string) resumeState {
	if path == "" {
		return resumeState{}
	}
	parts := strings.Split(path, ":")
	if len(parts) < 4 {
		return resumeState{}
	}
	n := len(parts)
	head := strings.Join(parts[:n-3], ":")
	var s resumeState
	if head != "" {
		for _, p := range strings.Split(head, ".") {
			idx, err := strconv.Atoi(p)
			if err != nil || idx < 0 {
				return resumeState{}
			}
			s.children = append(s.children, idx)
		}
	}
	s.byteOff, _ = strconv.Atoi(parts[n-3])
	s.refIdx, _ = strconv.Atoi(parts[n-2])
	s.frag, _ = strconv.Atoi(parts[n-1])
	if s.byteOff < 0 || s.refIdx < 0 || s.frag < 0 {
		return resumeState{}
	}
	return s
}

type ReaderPage struct {
	Nodes        []ReaderDocumentNode
	Next         *ReaderPagePosition
	Complete     bool
	ContentBytes int
	NodeCount    int
	Warnings     []string
}

type ReaderBudgetError struct {
	Code string
}

func (e *ReaderBudgetError) Error() string {
	if e.Code == "document_too_large" {
		return "source exceeds the 8 MiB interactive document budget"
	}
	return "parsed document exceeds the 65536 node budget"
}

var readerMarkdown = goldmark.New(
	goldmark.WithExtensions(extension.Table, extension.TaskList),
	goldmark.WithParserOptions(parser.WithAutoHeadingID()),
)

var workspaceMarkdown = goldmark.New(
	goldmark.WithExtensions(extension.Table, extension.TaskList),
	goldmark.WithParserOptions(parser.WithAutoHeadingID(), parser.WithInlineParsers(util.Prioritized(ReaderMathParser(), 0))),
)

func BuildReaderDocument(body string) (ReaderDocument, error) {
	return BuildReaderDocumentWithFences(body, nil)
}

func BuildReaderDocumentWithFences(body string, fences map[string]func(string) FenceResult) (ReaderDocument, error) {
	return buildReaderDocument(body, fences, nil, nil, readerDocumentOptions{})
}

func BuildReaderDocumentForWorkspace(body string, fences map[string]func(string) FenceResult, editorNodes bool) (ReaderDocument, error) {
	return buildReaderDocument(body, fences, nil, nil, readerDocumentOptions{outlineRatio: true, editorNodes: editorNodes})
}

type readerDocumentOptions struct {
	outlineRatio bool
	editorNodes  bool
}

func buildReaderDocument(body string, fences map[string]func(string) FenceResult, annotations *[]ReaderRichAnnotation, embeds *[]ReaderEmbedCandidate, opts readerDocumentOptions) (ReaderDocument, error) {
	if len(body) > ReaderSourceMaxBytes {
		return ReaderDocument{}, &ReaderBudgetError{Code: "document_too_large"}
	}
	doc := ReaderDocument{AnchorIndex: map[string]int{}, BlockRefs: map[string]string{}, Warnings: []string{}}
	source := []byte(body)
	md := readerMarkdown
	if opts.editorNodes {
		md = workspaceMarkdown
	}
	parsed := md.Parser().Parse(text.NewReader(source))
	var legacyTitles map[int]string

	var build func(ast.Node, int) []ReaderDocumentNode
	build = func(parent ast.Node, depth int) []ReaderDocumentNode {
		nodes := make([]ReaderDocumentNode, 0)
		for child := parent.FirstChild(); child != nil; child = child.NextSibling() {
			if doc.NodeCount >= ReaderTotalMaxNodes {
				return nodes
			}
			var node ReaderDocumentNode
			var mathSpans map[*readerInlineMath][2]int
			switch t := child.(type) {
			case *ast.Heading:
				node.Type = "heading"
				node.Text, node.Tokens, mathSpans = readerNodeTextTokens(t, source)
				anchorTitle := node.Text
				if opts.editorNodes && readerHeadingContainsMath(t) {
					if legacyTitles == nil {
						legacyTitles = readerHeadingTitles(source)
					}
					if lt, ok := legacyTitles[t.Lines().At(0).Start]; ok {
						anchorTitle = lt
					}
				}
				node.Anchor = headingAnchor(anchorTitle, &doc)
				if t.Level >= 1 && t.Level <= 6 && node.Text != "" {
					entry := ReaderOutlineEntry{Anchor: node.Anchor, Title: node.Text, Level: t.Level}
					if opts.outlineRatio && t.Lines().Len() > 0 {
						start := bytes.LastIndexByte(source[:t.Lines().At(0).Start], '\n') + 1
						ratio := float64(start) / float64(len(source))
						entry.PositionRatio = &ratio
					}
					doc.Outline = append(doc.Outline, entry)
				}
			case *ast.FencedCodeBlock:
				node.Type, node.Anchor = "code", doc.reserveAnchor("code")
				fenceName := ""
				if t.Info != nil {
					fenceName = firstField(string(t.Info.Value(source)))
					node.Language = fenceName
				}
				mathLang := ""
				if opts.editorNodes {
					mathLang = readerFencedMathLanguage(fenceName)
				}
				if mathLang != "" {
					node.Type, node.Language, node.Text = "math_block", mathLang, readerFencedMathSource(t, source)
				} else if run, ok := fences[fenceName]; ok && fenceName != "" {
					arg := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(string(t.Info.Value(source))), fenceName))
					if arg == "" {
						arg = strings.TrimSpace(string(t.Lines().Value(source)))
					}
					res := run(arg)
					dropped, truncated := 0, false
					node.Fence = fenceName
					if res.ErrorCode != "" {
						node.Type, node.ErrorCode, node.NextAction = "fence_failed", res.ErrorCode, res.NextAction
					} else {
						node.Type = "fence"
						node.Payload = BoundPayload(res.Payload, &dropped, &truncated)
						if encoded, err := json.Marshal(node.Payload); err == nil {
							node.payloadBytes = len(encoded)
						}
						if truncated || res.Truncated {
							doc.Warnings = append(doc.Warnings, "fence_payload_truncated")
						}
					}
				} else {
					node.Text = string(t.Lines().Value(source))
					if opts.editorNodes && node.Language == "" {
						node.InferredLanguage = inferReaderCodeLanguage(node.Text)
					}
				}
			case *ast.CodeBlock:
				node.Type, node.Anchor, node.Text = "code", doc.reserveAnchor("code"), string(t.Lines().Value(source))
				if opts.editorNodes {
					node.InferredLanguage = inferReaderCodeLanguage(node.Text)
				}
			case *ast.List:
				node.Type, node.Anchor, node.Children = "list", doc.reserveAnchor("list"), build(t, depth+1)
			case *ast.ListItem:
				node.Type, node.Anchor, node.Children = "paragraph", doc.reserveAnchor("item"), build(t, depth+1)
				if prefix, _ := taskCheckBoxPrefix(t); prefix != "" && len(node.Children) > 0 {
					c := &node.Children[0]
					c.Text = prefix + c.Text
					shift := len(prefix)
					shifted := make([][2]int, len(c.Tokens))
					for i, tok := range c.Tokens {
						shifted[i] = [2]int{tok[0] + shift, tok[1] + shift}
					}
					c.Tokens = shifted
					shiftMathSpans(c.Children, shift, nil)
				}
			case *ast.Blockquote:
				node.Type, node.Anchor, node.Children = "quote", doc.reserveAnchor("quote"), build(t, depth+1)
			case *goldmarkast.Table:
				node.Type, node.Anchor = "table", doc.reserveAnchor("table")
				node.Header, node.Text, node.Children, node.Tokens = tableContent(t, source, node.Anchor)
				doc.NodeCount += len(node.Children)
			case *ast.HTMLBlock:
				node.Type, node.Anchor, node.Text = "unsupported", doc.reserveAnchor("html"), htmlBlockText(t, source)
			case *ast.ThematicBreak:
				node.Type, node.Anchor = "unsupported", doc.reserveAnchor("break")
			default:
				node.Type, node.Anchor = "paragraph", doc.reserveAnchor("block")
				node.Text, node.Tokens, mathSpans = readerNodeTextTokens(child, source)
				if p, ok := child.(*ast.Paragraph); opts.editorNodes && ok {
					if m, ok := readerDisplayMath(p, source); ok {
						node.Type, node.Language, node.Text, node.Tokens = "math_block", "tex", m, nil
					}
				}
			}
			if node.Children == nil && (node.Type == "paragraph" || node.Type == "heading") {
				node.Children = append(node.Children, inlineRefs(child, source, node.Anchor, mathSpans)...)
				doc.NodeCount += len(node.Children)
			}
			doc.NodeCount++
			doc.TextBytes += readerNodeTextBytes(node)
			if annotations != nil {
				if ann, ok := readerRichAnnotation(child, source, node.Anchor); ok {
					*annotations = append(*annotations, ann)
					if len(*annotations) > readerRichMaxAnnotations {
						doc.NodeCount = ReaderTotalMaxNodes
						return nodes
					}
				}
			}
			if embeds != nil {
				if cand, ok := readerEmbedCandidate(child, source, node.Anchor); ok {
					if len(*embeds) >= 32 || len(cand.Raw) > 2048 {
						doc.NodeCount = ReaderTotalMaxNodes
						return nodes
					}
					*embeds = append(*embeds, cand)
				}
			}
			if depth == 0 {
				doc.AnchorIndex[node.Anchor] = len(nodes)
				if id := readerParagraphBlockID(child, source); id != "" {
					if _, exists := doc.BlockRefs[id]; exists {
						doc.BlockRefs[id] = ""
					} else {
						doc.BlockRefs[id] = node.Anchor
					}
				}
			}
			nodes = append(nodes, node)
		}
		return nodes
	}

	doc.Blocks = build(parsed, 0)
	if len(body) <= ReaderSourceMaxBytes && doc.NodeCount >= ReaderTotalMaxNodes {
		return doc, &ReaderBudgetError{Code: "document_budget_exceeded"}
	}
	normalizeChildAnchors(&doc)
	return doc, nil
}

func normalizeChildAnchors(doc *ReaderDocument) {
	claim := func(anchor string, top int) string {
		if _, exists := doc.AnchorIndex[anchor]; !exists {
			doc.AnchorIndex[anchor] = top
			return anchor
		}
		for suffix := 2; ; suffix++ {
			cand := fmt.Sprintf("%s-%d", anchor, suffix)
			if _, taken := doc.AnchorIndex[cand]; !taken {
				doc.AnchorIndex[cand] = top
				return cand
			}
		}
	}
	var walk func([]ReaderDocumentNode, int)
	walk = func(nodes []ReaderDocumentNode, top int) {
		for i := range nodes {
			n := &nodes[i]
			if n.Type == "link" || n.Type == "image" || n.Type == "math_inline" {
				n.Anchor = claim(n.Anchor, top)
			} else if n.Anchor != "" {
				doc.AnchorIndex[n.Anchor] = top
			}
			if len(n.Children) > 0 {
				walk(n.Children, top)
			}
		}
	}
	for top := range doc.Blocks {
		walk(doc.Blocks[top].Children, top)
	}
}

func (d *ReaderDocument) uniqueFragmentAnchor(anchor string) string {
	if _, exists := d.AnchorIndex[anchor]; !exists {
		return anchor
	}
	for suffix := 2; ; suffix++ {
		if cand := fmt.Sprintf("%s-x%d", anchor, suffix); func() bool { _, ok := d.AnchorIndex[cand]; return !ok }() {
			return cand
		}
	}
}

func (d *ReaderDocument) claimAnchor(base string) string {
	anchor := base
	for i := 2; ; i++ {
		if _, exists := d.AnchorIndex[anchor]; !exists {
			break
		}
		anchor = fmt.Sprintf("%s-%d", base, i)
	}
	d.AnchorIndex[anchor] = len(d.AnchorIndex)
	return anchor
}

func (d *ReaderDocument) reserveAnchor(prefix string) string {
	idx := len(d.AnchorIndex) + 1
	for {
		anchor := fmt.Sprintf("%s-%d", prefix, idx)
		if _, exists := d.AnchorIndex[anchor]; !exists {
			d.AnchorIndex[anchor] = len(d.Blocks)
			return anchor
		}
		idx++
	}
}

func countReaderNodes(node ReaderDocumentNode) int {
	count := 1
	for _, c := range node.Children {
		count += countReaderNodes(c)
	}
	return count
}

func headerTextBytes(headers []string) int {
	n := 0
	for _, h := range headers {
		n += len(h)
	}
	return n
}

func readerNodeTextBytes(node ReaderDocumentNode) int {
	total := len(node.Text) + len(node.Alt) + node.payloadBytes + headerTextBytes(node.Header)
	for _, c := range node.Children {
		total += readerNodeTextBytes(c)
	}
	return total
}

func fragmentable(block ReaderDocumentNode) bool {
	if len(block.Children) == 0 && block.Text == "" {
		return false
	}
	for _, c := range block.Children {
		if (c.Type != "link" && c.Type != "image" && c.Type != "math_inline") || len(c.Children) > 0 {
			return false
		}
	}
	return true
}

func ReaderOutlinePage(doc ReaderDocument, offset int) (entries []ReaderOutlineEntry, next int) {
	end := min(offset+ReaderOutlinePageSize, len(doc.Outline))
	offset = min(offset, len(doc.Outline))
	if end < len(doc.Outline) {
		next = end
	}
	return doc.Outline[offset:end], next
}

func LocateReaderAnchor(doc ReaderDocument, anchor string) int {
	if idx, ok := doc.AnchorIndex[anchor]; ok {
		return idx
	}
	return -1
}

func PaginateReaderDocument(doc ReaderDocument, pos ReaderPagePosition) ReaderPage {
	page := ReaderPage{Nodes: []ReaderDocumentNode{}, Warnings: []string{}}
	e := &pageEmitter{document: &doc, page: &page, textBudget: ReaderPageMaxTextBytes, nodeBudget: ReaderPageMaxNodes}
	idx := max(pos.BlockIndex, 0)
	for idx < len(doc.Blocks) && e.nodeBudget > 0 {
		state := resumeState{}
		if idx == pos.BlockIndex {
			state = parseResume(pos.Path)
		}
		e.resume, e.aborted = resumeState{}, false
		if done := e.emitNode(doc.Blocks[idx], state); e.aborted || !done {
			page.Next = &ReaderPagePosition{BlockIndex: idx, Path: e.resume.serialize(), DroppedBlocks: pos.DroppedBlocks + e.dropped}
			return page
		}
		idx++
	}
	if idx < len(doc.Blocks) {
		page.Next = &ReaderPagePosition{BlockIndex: idx, DroppedBlocks: pos.DroppedBlocks + e.dropped}
		return page
	}
	page.Complete = e.dropped == 0 && pos.DroppedBlocks == 0
	if len(doc.Warnings) > 0 {
		page.Warnings = append(page.Warnings, doc.Warnings...)
		page.Complete = false
	}
	return page
}

type pageEmitter struct {
	document   *ReaderDocument
	page       *ReaderPage
	textBudget int
	nodeBudget int
	dropped    int
	resume     resumeState
	aborted    bool
}

func (e *pageEmitter) commit(node ReaderDocumentNode, textBytes, nodeCount int) {
	e.page.Nodes = append(e.page.Nodes, node)
	e.page.ContentBytes += textBytes
	e.page.NodeCount += nodeCount
	e.textBudget -= textBytes
	e.nodeBudget -= nodeCount
}

func (e *pageEmitter) drop() bool {
	e.page.Warnings = append(e.page.Warnings, "block_exceeds_page_budget")
	e.dropped++
	return true
}

func (e *pageEmitter) abort(state resumeState) bool {
	e.resume, e.aborted = state, true
	return false
}

func (e *pageEmitter) emitNode(node ReaderDocumentNode, state resumeState) bool {
	total, nodes := readerNodeTextBytes(node), countReaderNodes(node)
	if len(state.children) == 0 && state.byteOff == 0 && state.refIdx == 0 && total <= e.textBudget && nodes <= e.nodeBudget {
		e.commit(node, total, nodes)
		return true
	}
	if fragmentable(node) {
		return e.emitFragmentingLeaf(node, state)
	}
	if len(node.Children) == 0 {
		if total > ReaderPageMaxTextBytes || nodes > ReaderPageMaxNodes {
			return e.drop()
		}
		if total > e.textBudget || nodes > e.nodeBudget {
			return e.abort(state)
		}
		e.commit(node, total, nodes)
		return true
	}
	return e.emitStructural(node, state)
}

func (e *pageEmitter) emitFragmentingLeaf(node ReaderDocumentNode, state resumeState) bool {
	if state.fresh() && len(e.page.Nodes) > 0 && readerNodeTextBytes(node) <= ReaderPageMaxTextBytes && countReaderNodes(node) <= ReaderPageMaxNodes {
		return e.abort(state)
	}
	headerBytes := headerTextBytes(node.Header)
	text, refs := node.Text, node.Children
	if state.refIdx < len(refs) {
		budget, nodesAvail := e.textBudget-headerBytes, e.nodeBudget-1
		batch := make([]ReaderDocumentNode, 0, len(refs)-state.refIdx)
		refBytes, i := 0, state.refIdx
		for i < len(refs) {
			size := readerNodeTextBytes(refs[i])
			if len(batch) == 0 && size > ReaderPageMaxTextBytes {
				e.drop()
				i++
				continue
			}
			if len(batch) > 0 && (refBytes+size > budget || len(batch)+1 > nodesAvail) {
				break
			}
			if len(batch) == 0 && (refBytes+size > budget || nodesAvail < 1) {
				if headerBytes+size > ReaderPageMaxTextBytes {
					return e.drop()
				}
				return e.abort(resumeState{children: state.children, byteOff: state.byteOff, refIdx: i, frag: state.frag})
			}
			batch = append(batch, refs[i])
			refBytes += size
			i++
		}
		if len(batch) == 0 {
			return e.abort(resumeState{children: state.children, byteOff: state.byteOff, refIdx: i, frag: state.frag})
		}
		textPart := ""
		if state.byteOff == 0 {
			if rem := budget - refBytes; rem > 0 && len(text) > 0 {
				end := len(text)
				if state.byteOff+rem < end {
					end = safeSplitPointBytes(text, state.byteOff, state.byteOff+rem, node.Tokens)
				}
				if end > state.byteOff {
					textPart = text[state.byteOff:end]
				}
			}
		}
		newByte := state.byteOff + len(textPart)
		done := i >= len(refs) && newByte >= len(text)
		frag := ReaderDocumentNode{
			Type: "continuation", Anchor: e.document.uniqueFragmentAnchor(fmt.Sprintf("%s-f%d", node.Anchor, state.frag+1)),
			BlockAnchor: node.Anchor, OriginalType: node.Type, Language: node.Language, InferredLanguage: node.InferredLanguage,
			Header: node.Header, FragmentIndex: state.frag + 1, LastFragment: done, Text: textPart, Children: batch,
		}
		e.commit(frag, len(textPart)+headerBytes+refBytes, len(batch)+1)
		if done {
			return true
		}
		return e.abort(resumeState{children: state.children, byteOff: newByte, refIdx: i, frag: state.frag + 1})
	}
	unit := indivisibleUnitSize(text, state.byteOff, node.Tokens)
	budget := e.textBudget - headerBytes
	if budget < unit || e.nodeBudget < 1 {
		if headerBytes+unit > ReaderPageMaxTextBytes {
			return e.drop()
		}
		return e.abort(state)
	}
	if state.byteOff >= len(text) {
		return true
	}
	fragment, next, done := fragmentReaderBlockTokens(node, state.byteOff, state.frag, budget, node.Tokens)
	fragment.LastFragment = done
	if fragment.Text == "" && !done {
		if len(e.page.Nodes) > 0 || len(e.page.Warnings) > 0 || headerBytes+unit <= ReaderPageMaxTextBytes {
			return e.abort(state)
		}
		return e.drop()
	}
	fragment.Anchor = e.document.uniqueFragmentAnchor(fragment.Anchor)
	fragment.Children = nil
	e.commit(fragment, len(fragment.Text)+headerBytes, 1)
	if done {
		return true
	}
	return e.abort(resumeState{children: state.children, byteOff: next, refIdx: state.refIdx, frag: state.frag + 1})
}

func (e *pageEmitter) emitStructural(node ReaderDocumentNode, state resumeState) bool {
	if len(state.children) == 0 && len(e.page.Nodes) > 0 && readerNodeTextBytes(node) <= ReaderPageMaxTextBytes && countReaderNodes(node) <= ReaderPageMaxNodes {
		return e.abort(state)
	}
	start, sub := 0, resumeState{}
	if len(state.children) > 0 {
		start = min(state.children[0], len(node.Children))
		sub = resumeState{children: state.children[1:], byteOff: state.byteOff, refIdx: state.refIdx, frag: state.frag}
	}
	taken := make([]ReaderDocumentNode, 0, len(node.Children)-start)
	takenBytes, takenNodes, i, blockEmitted := 0, 0, start, false
	recurseChild := func(child ReaderDocumentNode, childState resumeState) bool {
		if !e.emitNode(child, childState) {
			e.resume = resumeState{children: append([]int{i}, e.resume.children...), byteOff: e.resume.byteOff, refIdx: e.resume.refIdx, frag: e.resume.frag}
			return false
		}
		i++
		blockEmitted = true
		return true
	}
	for i < len(node.Children) {
		child := node.Children[i]
		cb, cn := readerNodeTextBytes(child), countReaderNodes(child)
		resumingInto := len(state.children) > 0 && i == state.children[0]
		if resumingInto && !sub.fresh() {
			if !recurseChild(child, sub) {
				return false
			}
			state.children, sub = nil, resumeState{}
			continue
		}
		if len(taken) > 0 && (takenBytes+cb > e.textBudget || takenNodes+cn+1 > e.nodeBudget) {
			break
		}
		if len(taken) == 0 && (cb > e.textBudget || cn+1 > e.nodeBudget) {
			if len(e.page.Nodes) > 0 {
				return e.abort(resumeState{children: []int{i}})
			}
			if !recurseChild(child, resumeState{}) {
				return false
			}
			continue
		}
		taken = append(taken, child)
		takenBytes += cb
		takenNodes += cn
		if resumingInto {
			state.children, sub = nil, resumeState{}
		}
		i++
	}
	if len(taken) > 0 {
		slice := node
		if start > 0 || i < len(node.Children) || blockEmitted {
			slice.Anchor = e.document.uniqueFragmentAnchor(fmt.Sprintf("%s-p%d", node.Anchor, start+1))
		}
		slice.Text, slice.Children = "", taken
		e.commit(slice, takenBytes+headerTextBytes(node.Header), takenNodes+1)
	}
	if i < len(node.Children) {
		e.resume = resumeState{children: []int{i}}
		e.aborted = len(taken) > 0 || blockEmitted
		return false
	}
	return true
}

func readerNodeText(node ast.Node, source []byte) string {
	text, _, _ := readerNodeTextTokens(node, source)
	return text
}

func readerNodeTextTokens(node ast.Node, source []byte) (string, [][2]int, map[*readerInlineMath][2]int) {
	var b strings.Builder
	tokens := [][2]int{}
	var mathSpans map[*readerInlineMath][2]int
	var spanStack []int
	_ = ast.Walk(node, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if _, ok := n.(*ast.CodeSpan); ok {
			if entering {
				spanStack = append(spanStack, b.Len())
			} else if len(spanStack) > 0 {
				start := spanStack[len(spanStack)-1]
				spanStack = spanStack[:len(spanStack)-1]
				tokens = append(tokens, [2]int{start, b.Len()})
			}
			return ast.WalkContinue, nil
		}
		if !entering {
			return ast.WalkContinue, nil
		}
		switch t := n.(type) {
		case *ast.Text:
			b.Write(t.Value(source))
			if t.SoftLineBreak() || t.HardLineBreak() {
				b.WriteByte('\n')
			}
		case *ast.String:
			b.Write(t.Value)
		case *ast.RawHTML:
			b.Write(t.Segments.Value(source))
		case *ast.AutoLink:
			b.Write(t.URL(source))
		case *readerInlineMath:
			start := b.Len()
			b.Write(t.segment.Value(source))
			span := [2]int{start, b.Len()}
			tokens = append(tokens, span)
			if mathSpans == nil {
				mathSpans = map[*readerInlineMath][2]int{}
			}
			mathSpans[t] = span
		}
		return ast.WalkContinue, nil
	})
	return b.String(), tokens, mathSpans
}

func taskCheckBoxPrefix(item ast.Node) (string, bool) {
	first := item.FirstChild()
	if first == nil {
		return "", false
	}
	prefix, checked := "", false
	_ = ast.Walk(first, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		if _, isList := n.(*ast.List); isList {
			return ast.WalkSkipChildren, nil
		}
		if box, ok := n.(*goldmarkast.TaskCheckBox); ok {
			checked = box.IsChecked
			if checked {
				prefix = "[x] "
			} else {
				prefix = "[ ] "
			}
			return ast.WalkStop, nil
		}
		return ast.WalkContinue, nil
	})
	return prefix, checked
}

func fragmentReaderBlockTokens(block ReaderDocumentNode, startByte, fragmentIndex, budget int, tokens [][2]int) (ReaderDocumentNode, int, bool) {
	text := block.Text
	if budget <= 0 {
		budget = 1
	}
	end := startByte + budget
	if end >= len(text) {
		end = len(text)
	} else {
		end = safeSplitPointBytes(text, startByte, end, tokens)
	}
	if end <= startByte {
		end = startByte
	}
	original := "paragraph"
	switch block.Type {
	case "heading", "paragraph", "code", "table", "math_block":
		original = block.Type
	}
	frag := ReaderDocumentNode{
		Type: "continuation", Anchor: fmt.Sprintf("%s-f%d", block.Anchor, fragmentIndex+1),
		BlockAnchor: block.Anchor, OriginalType: original, Language: block.Language,
		InferredLanguage: block.InferredLanguage, Header: block.Header,
		FragmentIndex: fragmentIndex + 1, LastFragment: end >= len(text), Text: text[startByte:end],
	}
	return frag, end, end >= len(text)
}

func safeSplitPointBytes(text string, start, end int, tokens [][2]int) int {
	point := safeSplitPointInner(text, start, end)
	for _, tok := range tokens {
		if tok[0] < point && point < tok[1] {
			if tok[0] > start {
				return tok[0]
			}
			return start
		}
	}
	return point
}

func safeSplitPointInner(text string, start, end int) int {
	if b := strings.LastIndexByte(text[start:end], '\n'); b >= 0 {
		return start + b + 1
	}
	for off := end - 1; off >= start; off-- {
		switch text[off] {
		case ';':
			return backToRuneStart(text, start, end)
		case '&':
			if entityLengthAt(text, off) > 0 {
				return backToRuneStart(text, start, off)
			}
		}
	}
	return backToRuneStart(text, start, end)
}

func entityLengthAt(text string, offset int) int {
	i := offset + 1
	if i >= len(text) {
		return 0
	}
	if text[i] == '#' {
		i++
		hex := i < len(text) && (text[i] == 'x' || text[i] == 'X')
		if hex {
			i++
		}
		digits := 0
		for i < len(text) {
			c := text[i]
			if (c >= '0' && c <= '9') || (hex && ((c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F'))) {
				digits++
				i++
			} else {
				break
			}
		}
		if digits == 0 {
			return 0
		}
	} else {
		for limit := min(len(text), offset+41); i < limit; i++ {
			c := text[i]
			if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')) {
				break
			}
		}
	}
	if i > offset+1 && i < len(text) && text[i] == ';' {
		return i - offset + 1
	}
	return 0
}

func backToRuneStart(text string, start, end int) int {
	for end > start && !utf8.RuneStart(text[end]) {
		end--
	}
	return end
}

func inlineRefs(parent ast.Node, source []byte, blockAnchor string, mathSpans map[*readerInlineMath][2]int) []ReaderDocumentNode {
	children := make([]ReaderDocumentNode, 0)
	_ = ast.Walk(parent, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch t := node.(type) {
		case *ast.AutoLink:
			u := string(t.URL(source))
			children = append(children, ReaderDocumentNode{Type: "link", Anchor: fmt.Sprintf("%s-link-%d", blockAnchor, len(children)+1), Text: u, Ref: u})
		case *ast.Link:
			children = append(children, ReaderDocumentNode{Type: "link", Anchor: fmt.Sprintf("%s-link-%d", blockAnchor, len(children)+1), Text: readerNodeText(t, source), Ref: string(t.Destination)})
		case *ast.Image:
			children = append(children, ReaderDocumentNode{Type: "image", Anchor: fmt.Sprintf("%s-image-%d", blockAnchor, len(children)+1), Alt: readerNodeText(t, source), Ref: string(t.Destination)})
		case *readerInlineMath:
			span := mathSpans[t]
			children = append(children, ReaderDocumentNode{Type: "math_inline", Anchor: fmt.Sprintf("%s-math-%d", blockAnchor, len(children)+1), Text: t.source(source), Language: "tex", SpanStart: &span[0], SpanEnd: &span[1]})
		}
		return ast.WalkContinue, nil
	})
	return children
}

func shiftMathSpans(children []ReaderDocumentNode, textOffset int, headerIndex *int) {
	for i := range children {
		if c := &children[i]; c.Type == "math_inline" {
			start, end := *c.SpanStart+textOffset, *c.SpanEnd+textOffset
			c.SpanStart, c.SpanEnd, c.SpanHeaderIndex = &start, &end, headerIndex
		}
	}
}

func tableContent(table *goldmarkast.Table, source []byte, blockAnchor string) (header []string, body string, children []ReaderDocumentNode, tokens [][2]int) {
	header, children, tokens = []string{}, []ReaderDocumentNode{}, [][2]int{}
	var text strings.Builder
	appendCellRefs := func(cell ast.Node, spans map[*readerInlineMath][2]int, textOffset int, headerIndex *int) {
		refs := inlineRefs(cell, source, blockAnchor, spans)
		shiftMathSpans(refs, textOffset, headerIndex)
		for _, ref := range refs {
			ref.Anchor = fmt.Sprintf("%s-cell-%d", blockAnchor, len(children)+1)
			children = append(children, ref)
		}
	}
	rowIndex := 0
	for child := table.FirstChild(); child != nil; child = child.NextSibling() {
		if head, ok := child.(*goldmarkast.TableHeader); ok {
			for cell := head.FirstChild(); cell != nil; cell = cell.NextSibling() {
				cellText, _, spans := readerNodeTextTokens(cell, source)
				col := len(header)
				appendCellRefs(cell, spans, 0, &col)
				header = append(header, cellText)
			}
			continue
		}
		row, ok := child.(*goldmarkast.TableRow)
		if !ok {
			continue
		}
		if rowIndex > 0 {
			text.WriteByte('\n')
		}
		rowIndex++
		for cell := row.FirstChild(); cell != nil; cell = cell.NextSibling() {
			if cell != row.FirstChild() {
				text.WriteByte('\t')
			}
			offset := text.Len()
			cellText, cellTokens, spans := readerNodeTextTokens(cell, source)
			for _, tok := range cellTokens {
				tokens = append(tokens, [2]int{tok[0] + offset, tok[1] + offset})
			}
			appendCellRefs(cell, spans, offset, nil)
			text.WriteString(cellText)
		}
	}
	return header, text.String(), children, tokens
}

func htmlBlockText(block *ast.HTMLBlock, source []byte) string {
	var b strings.Builder
	if lines := block.Lines(); lines != nil {
		b.Write(lines.Value(source))
	}
	if block.HasClosure() {
		b.Write(block.ClosureLine.Value(source))
	}
	return b.String()
}

func headingAnchor(title string, doc *ReaderDocument) string {
	slug := strings.Trim(strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsNumber(r) || r == '-' {
			return unicode.ToLower(r)
		}
		return '-'
	}, title), "-")
	if slug == "" {
		slug = "heading"
	}
	if runes := []rune(slug); len(runes) > 80 {
		slug = string(runes[:80])
	}
	return doc.claimAnchor(slug)
}

func readerHeadingContainsMath(heading *ast.Heading) bool {
	found := false
	_ = ast.Walk(heading, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if _, ok := node.(*readerInlineMath); entering && ok {
			found = true
			return ast.WalkStop, nil
		}
		return ast.WalkContinue, nil
	})
	return found
}

func readerHeadingTitles(source []byte) map[int]string {
	titles := map[int]string{}
	_ = ast.Walk(readerMarkdown.Parser().Parse(text.NewReader(source)), func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if h, ok := node.(*ast.Heading); entering && ok && h.Lines().Len() > 0 {
			titles[h.Lines().At(0).Start] = readerNodeText(h, source)
			return ast.WalkSkipChildren, nil
		}
		return ast.WalkContinue, nil
	})
	return titles
}

func firstField(value string) string {
	if fields := strings.Fields(value); len(fields) > 0 {
		return fields[0]
	}
	return ""
}

func indivisibleUnitSize(text string, offset int, tokens [][2]int) int {
	if offset >= len(text) {
		return 1
	}
	for _, tok := range tokens {
		if tok[0] <= offset && offset < tok[1] {
			return tok[1] - offset
		}
	}
	if text[offset] == '&' {
		if n := entityLengthAt(text, offset); n > 0 {
			return n
		}
	}
	for _, r := range text[offset:] {
		return utf8.RuneLen(r)
	}
	return 1
}
