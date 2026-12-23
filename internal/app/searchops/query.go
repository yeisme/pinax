package searchops

import (
	"cmp"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/yeisme/pinax/internal/domain"
	noteindex "github.com/yeisme/pinax/internal/index"
)

type (
	QueryRequest struct {
		Limit        int
		Sort, Cursor string
	}
	Request struct {
		VaultPath, Query, Group, Folder, Kind, Status               string
		CreatedAfter, UpdatedAfter, LinkTarget, Sort, Engine        string
		LazyIndex, At, ChangedSince, Revision, Trust, Stale         string
		Tags                                                        []string
		HasAttachment, AllowStale, IncludeDirty, Facets, TrustAware bool
		Limit                                                       int
	}
	Result struct {
		Engine               string                     `json:"engine"`
		IndexStatus          string                     `json:"index_status,omitempty"`
		IndexLoaded          string                     `json:"index_loaded,omitempty"`
		Total                int                        `json:"total"`
		Returned             int                        `json:"returned"`
		Notes                []domain.Note              `json:"notes,omitempty"`
		Results              []noteindex.ResultItem     `json:"results,omitempty"`
		AgentContexts        []domain.AgentContext      `json:"agent_contexts,omitempty"`
		LinkTargetStatus     string                     `json:"link_target_status,omitempty"`
		LinkTargetMatches    int                        `json:"link_target_matches,omitempty"`
		LinkTargetCandidates []domain.NoteLinkCandidate `json:"link_target_candidates,omitempty"`
		LazyIndex            string                     `json:"lazy_index,omitempty"`
		LazyIndexDeferred    bool                       `json:"lazy_index_deferred,omitempty"`
		Facets               *SearchFacets              `json:"facets,omitempty"`
	}
	LinkGraphBuilder func([]domain.Note) map[string][]domain.NoteLink
	LinkTargetFilter struct {
		Active     bool
		Status     string
		SourcePath map[string]bool
		Matches    int
		Candidates []domain.NoteLinkCandidate
	}
	SearchFacet struct {
		Value string `json:"value"`
		Count int    `json:"count"`
	}
	SearchFacets struct {
		Tag    []SearchFacet `json:"tag,omitempty"`
		Kind   []SearchFacet `json:"kind,omitempty"`
		Status []SearchFacet `json:"status,omitempty"`
		Folder []SearchFacet `json:"folder,omitempty"`
		Trust  []SearchFacet `json:"trust,omitempty"`
		Fresh  []SearchFacet `json:"fresh,omitempty"`
	}
	soTryErr struct{ err error }
)

var (
	FacetDimensionOrder   = []string{"tag", "kind", "status", "folder", "trust", "fresh"}
	querySourceExtractors = map[domain.QuerySource]func([]domain.Note) []domain.DatabaseRow{
		domain.QuerySourceTasks: noteindex.ExtractTaskRows, domain.QuerySourceRelations: noteindex.ExtractRelationRows, domain.QuerySourceLinks: noteindex.ExtractLinkRows, domain.QuerySourceBacklinks: noteindex.ExtractBacklinkRows, domain.QuerySourceAssets: noteindex.ExtractAssetRows,
	}
)

func cmdErr(code, msg, hint string) *domain.CommandError {
	return &domain.CommandError{Code: code, Message: msg, Hint: hint}
}
func soPick[T any](cond bool, a, b T) T {
	if cond {
		return a
	}
	return b
}
func soGuard(ok bool, code, msg, hint string) {
	if !ok {
		panic(soTryErr{cmdErr(code, msg, hint)})
	}
}
func soCatch(errp *error) {
	if r := recover(); r != nil {
		if te, ok := r.(soTryErr); ok {
			*errp = te.err
			return
		}
		panic(r)
	}
}
func nonEmptyOr(v, fallback string) string { return cmp.Or(strings.TrimSpace(v), fallback) }
func normChoice(v, fallback string, allowed ...string) string {
	v = strings.TrimSpace(v)
	return soPick(slices.Contains(allowed, v), v, fallback)
}
func checkForbiddenTokens(upper, fCode, fMsg, fHint, uCode, uPrefix, uHint string, unsupported []string) error {
	for _, f := range []string{" ENV(", " EXEC(", " READFILE(", " HTTP(", " FETCH("} {
		if strings.Contains(" "+upper, f) {
			return cmdErr(fCode, soPick(strings.HasSuffix(fMsg, ": "), fMsg+strings.TrimSpace(f), fMsg), fHint)
		}
	}
	for _, u := range unsupported {
		if strings.Contains(" "+upper+" ", u) {
			return cmdErr(uCode, uPrefix+strings.TrimSpace(u), uHint)
		}
	}
	return nil
}
func ExecuteQuery(notes []domain.Note, ast domain.QueryAST, req QueryRequest) domain.TableResult {
	extract := soPick(querySourceExtractors[ast.Source] != nil, querySourceExtractors[ast.Source], noteindex.ExtractPropertyRows)
	filtered := slices.DeleteFunc(extract(notes), func(r domain.DatabaseRow) bool { return !queryRowMatches(r, ast.Filters) })
	grouping := len(ast.Groups) > 0 || slices.ContainsFunc(ast.Select, func(s domain.QuerySelect) bool { return s.Aggregate != "" })
	if grouping {
		filtered = aggregateQueryRows(filtered, ast)
	}
	sorts := soPick(req.Sort != "", []domain.QuerySort{{Property: req.Sort, Direction: domain.SortAsc}}, ast.Sorts)
	if len(sorts) > 0 {
		slices.SortStableFunc(filtered, func(a, b domain.DatabaseRow) int {
			for _, s := range sorts {
				if c := cmp.Compare(a.Values[s.Property].String(), b.Values[s.Property].String()); c != 0 {
					return soPick(s.Direction == domain.SortDesc, -c, c)
				}
			}
			return cmp.Compare(a.Identity(), b.Identity())
		})
	}
	limit := cmp.Or(ast.Limit, 50)
	limit = soPick(req.Limit > 0 && (ast.Limit == 0 || req.Limit < limit), req.Limit, limit)
	offset, _ := strconv.Atoi(strings.TrimPrefix(strings.TrimSpace(req.Cursor), "offset:"))
	offset = min(max(offset, 0), len(filtered))
	pageRows, hasMore, nextCursor := filtered[offset:], false, ""
	if len(pageRows) > limit {
		hasMore, pageRows, nextCursor = true, pageRows[:limit], fmt.Sprintf("offset:%d", offset+limit)
	}
	for i := range pageRows {
		pageRows[i].Note.Body = ""
		if !grouping && len(ast.Select) > 0 {
			proj := make(map[string]domain.PropertyValue, len(ast.Select))
			for _, sel := range ast.Select {
				if v, ok := pageRows[i].Values[sel.Property]; ok {
					v.Name = querySelectOutputName(sel)
					proj[v.Name] = v
				}
			}
			pageRows[i].Values = proj
		}
	}
	return domain.TableResult{Columns: QueryColumns(ast.Select), Rows: pageRows, Page: domain.QueryPage{Limit: limit, Cursor: req.Cursor, NextCursor: nextCursor, HasMore: hasMore}}
}
func QueryColumns(selects []domain.QuerySelect) []string {
	cols := make([]string, len(selects))
	for i, s := range selects {
		cols[i] = querySelectOutputName(s)
	}
	return cols
}
func querySelectOutputName(s domain.QuerySelect) string {
	return soPick(s.Alias != "", s.Alias, soPick(s.Aggregate != "", strings.ToLower(string(s.Aggregate))+"_"+strings.ReplaceAll(s.Property, "*", "all"), s.Property))
}
func QuerySelectColumns(selects []domain.QuerySelect) string {
	return strings.Join(QueryColumns(selects), ",")
}
func ParseSQL(sql string) (ast domain.QueryAST, err error) {
	defer soCatch(&err)
	text, upper := strings.TrimSpace(sql), strings.ToUpper(strings.TrimSpace(sql))
	if err = checkForbiddenTokens(upper, "sql_forbidden_function", "Pinax SQL does not allow function calls: ", "Use only the safe SELECT/FROM/WHERE/ORDER BY/LIMIT subset", "sql_unsupported_clause", "Pinax SQL does not yet support clause: ", "Use SELECT ... FROM notes WHERE ... ORDER BY ... LIMIT ...", []string{" JOIN ", " UNION ", " INSERT ", " UPDATE ", " DELETE ", " DROP ", " ALTER ", " TABLE "}); err != nil {
		return
	}
	fromIdx := strings.Index(upper, " FROM ")
	soGuard(strings.HasPrefix(upper, "SELECT ") && fromIdx >= 0, "sql_parse_failed", "Pinax SQL must start with SELECT and include FROM", "For example, SELECT title FROM notes LIMIT 20")
	source, tail := splitFirst(strings.TrimSpace(text[fromIdx+6:]))
	ast = domain.QueryAST{Select: parseSelectList(strings.TrimSpace(text[7:fromIdx])), Source: domain.QuerySource(strings.ToLower(source))}
	soGuard(ast.Source == domain.QuerySourceNotes || querySourceExtractors[ast.Source] != nil, "sql_unsupported_source", "Pinax SQL does not yet support source: "+source, "Currently supported: FROM notes or FROM tasks")
	soGuard(len(ast.Select) > 0, "sql_parse_failed", "SELECT fields cannot be empty", "For example, SELECT title,status FROM notes")
	return ast, parseTailClauses(tail, &ast, false)
}
func ParseDataview(query string) (ast domain.QueryAST, err error) {
	defer soCatch(&err)
	text, upper := strings.TrimSpace(query), strings.ToUpper(strings.TrimSpace(query))
	soGuard(!strings.HasPrefix(upper, "DATAVIEWJS") && !strings.HasPrefix(upper, "```DATAVIEWJS"), "dataview_unsupported_clause", "DataviewJS is not supported", "Use TABLE, LIST, or TASK Dataview queries")
	if err = checkForbiddenTokens(upper, "dataview_forbidden_function", "Dataview query contains a forbidden function", "Use only the safe TABLE/LIST/TASK subset", "dataview_unsupported_clause", "Dataview query contains unsupported syntax: ", "Use TABLE, LIST, or TASK with FROM, WHERE, SORT, GROUP BY, and LIMIT", []string{" FLATTEN ", " JOIN ", " UNION ", " MAP(", " REDUCE("}); err != nil {
		return
	}
	mode, body := "", ""
	for _, m := range []string{"TABLE", "LIST", "TASK"} {
		if start, ok := clauseContentStart(text, m); ok {
			mode, body = m, strings.TrimSpace(text[start:])
			break
		}
	}
	soGuard(mode != "", "dataview_parse_failed", "Dataview query must start with TABLE, LIST, or TASK", "For example, TABLE title FROM #pinax LIMIT 5")
	fromIdx, fromBodyStart := indexClauseKeyword(body, "FROM"), -1
	if start, ok := clauseContentStart(body[max(fromIdx, 0):], "FROM"); fromIdx >= 0 && ok {
		fromBodyStart = fromIdx + start
	}
	soGuard(fromBodyStart >= 0, "dataview_parse_failed", "Dataview query is missing FROM", "Use FROM #tag or FROM \"folder\"")
	fromPart, tail := splitFirst(strings.TrimSpace(body[fromBodyStart:]))
	ast = domain.QueryAST{Source: domain.QuerySourceNotes, Select: []domain.QuerySelect{{Property: "title"}}}
	if mode == "TABLE" {
		ast.Select = parseSelectList(strings.TrimSpace(body[:fromIdx]))
	} else if mode == "TASK" {
		ast.Source, ast.Select = domain.QuerySourceTasks, []domain.QuerySelect{{Property: "text"}, {Property: "completed"}, {Property: "due"}}
	}
	switch fromPart = strings.TrimSpace(fromPart); {
	case fromPart == "":
		soGuard(false, "dataview_parse_failed", "FROM source cannot be empty", "Use FROM #tag or FROM \"folder\"")
	case strings.HasPrefix(fromPart, "#"):
		ast.Filters = append(ast.Filters, domain.QueryFilter{Property: "tags", Operator: domain.QueryOperatorContains, Value: strings.TrimPrefix(fromPart, "#")})
	case strings.HasPrefix(fromPart, "\"") && strings.HasSuffix(fromPart, "\""):
		ast.Filters = append(ast.Filters, domain.QueryFilter{Property: "folder", Operator: domain.QueryOperatorEquals, Value: unquote(fromPart)})
	default:
		soGuard(false, "dataview_unsupported_clause", "Unsupported Dataview FROM source: "+fromPart, "Pinax supports FROM #tag or FROM \"folder\"")
	}
	return ast, parseTailClauses(tail, &ast, true)
}
func queryRowMatches(row domain.DatabaseRow, filters []domain.QueryFilter) bool {
	for _, f := range filters {
		val, ok := row.Values[f.Property]
		got, want := val.String(), fmt.Sprint(f.Value)
		if !ok && f.Operator != domain.QueryOperatorIsEmpty {
			return false
		}
		var hit bool
		switch f.Operator {
		case domain.QueryOperatorNotEqual:
			hit = got != want
		case domain.QueryOperatorContains:
			hit = strings.Contains(got, want)
		case domain.QueryOperatorLike:
			hit = strings.Contains(strings.ToLower(got), strings.ToLower(strings.Trim(want, "%")))
		case domain.QueryOperatorIn:
			vals, _ := f.Value.([]string)
			hit = slices.Contains(vals, got)
		case domain.QueryOperatorGT, domain.QueryOperatorGTE, domain.QueryOperatorLT, domain.QueryOperatorLTE:
			hit = compareQueryValues(got, want, f.Operator)
		case domain.QueryOperatorExists, domain.QueryOperatorIsNotEmpty:
			hit = strings.TrimSpace(got) != ""
		case domain.QueryOperatorIsEmpty:
			hit = strings.TrimSpace(got) == ""
		default:
			hit = got == want
		}
		if !hit {
			return false
		}
	}
	return true
}
func compareQueryValues(got, want string, op domain.QueryOperator) bool {
	c := cmp.Compare(got, want)
	if l, e1 := strconv.ParseFloat(got, 64); e1 == nil {
		if r, e2 := strconv.ParseFloat(want, 64); e2 == nil {
			c = cmp.Compare(l, r)
		}
	}
	return (op == domain.QueryOperatorGT && c > 0) || (op == domain.QueryOperatorGTE && c >= 0) || (op == domain.QueryOperatorLT && c < 0) || (op == domain.QueryOperatorLTE && c <= 0)
}
func aggregateQueryRows(rows []domain.DatabaseRow, ast domain.QueryAST) []domain.DatabaseRow {
	groups, order := map[string]*domain.DatabaseRow{}, []string{}
	for _, row := range rows {
		parts := make([]string, len(ast.Groups))
		for i, name := range ast.Groups {
			parts[i] = row.Values[name].String()
		}
		key := cmp.Or(strings.Join(parts, "\x00"), "all")
		g := groups[key]
		if g == nil {
			g = &domain.DatabaseRow{Source: "group:" + key, Values: map[string]domain.PropertyValue{}}
			for _, name := range ast.Groups {
				if v, ok := row.Values[name]; ok {
					g.Values[name] = v
				}
			}
			for _, sel := range ast.Select {
				if v, ok := row.Values[sel.Property]; sel.Aggregate == "" && ok {
					v.Name = querySelectOutputName(sel)
					g.Values[v.Name] = v
				}
			}
			groups[key], order = g, append(order, key)
		}
		for _, sel := range ast.Select {
			if sel.Aggregate == "" {
				continue
			}
			name := querySelectOutputName(sel)
			if sel.Aggregate == domain.QueryAggregateCount {
				n, _ := g.Values[name].Value.(int)
				g.Values[name] = domain.PropertyValue{Name: name, Type: domain.PropertyTypeNumber, Raw: strconv.Itoa(n + 1), Value: n + 1, Source: "aggregate"}
			} else if v, ok := row.Values[sel.Property]; !ok || v.String() == "" {
				continue
			} else if sel.Aggregate == domain.QueryAggregateStatusSummary {
				counts := map[string]int{}
				for part := range strings.SplitSeq(g.Values[name].String(), ",") {
					if k, val, cut := strings.Cut(strings.TrimSpace(part), ":"); cut && strings.TrimSpace(k) != "" {
						counts[strings.TrimSpace(k)], _ = strconv.Atoi(strings.TrimSpace(val))
					}
				}
				counts[v.String()]++
				var sp []string
				for _, k := range slices.Sorted(maps.Keys(counts)) {
					sp = append(sp, k+":"+strconv.Itoa(counts[k]))
				}
				s := strings.Join(sp, ",")
				g.Values[name] = domain.PropertyValue{Name: name, Type: domain.PropertyTypeString, Raw: s, Value: s, Source: "aggregate"}
			} else if cur, has := g.Values[name]; !has || compareQueryValues(v.String(), cur.String(), soPick(sel.Aggregate == domain.QueryAggregateMin, domain.QueryOperatorLT, domain.QueryOperatorGT)) {
				g.Values[name] = domain.PropertyValue{Name: name, Type: v.Type, Raw: v.String(), Value: v.Value, Source: "aggregate"}
			}
		}
	}
	out := make([]domain.DatabaseRow, len(order))
	for i, key := range order {
		out[i] = *groups[key]
	}
	return out
}
func parseSelectList(part string) (selects []domain.QuerySelect) {
	for _, item := range splitRespectQuotes(part, ",", false) {
		fields := strings.Fields(item)
		if len(fields) == 0 {
			continue
		}
		raw, upper := strings.TrimSpace(fields[0]), strings.ToUpper(strings.TrimSpace(fields[0]))
		sel := domain.QuerySelect{Property: raw}
		for _, agg := range []domain.QueryAggregate{domain.QueryAggregateStatusSummary, domain.QueryAggregateCount, domain.QueryAggregateLatest, domain.QueryAggregateMin, domain.QueryAggregateMax} {
			if pfx := string(agg) + "("; strings.HasPrefix(upper, pfx) && strings.HasSuffix(raw, ")") {
				sel = domain.QuerySelect{Property: nonEmptyOr(raw[len(pfx):len(raw)-1], "*"), Aggregate: agg}
				break
			}
		}
		if len(fields) >= 3 && strings.EqualFold(fields[1], "AS") {
			sel.Alias = fields[2]
		}
		selects = append(selects, sel)
	}
	return
}
func parseTailClauses(tail string, ast *domain.QueryAST, dataview bool) (err error) {
	defer soCatch(&err)
	rem, clauses := strings.TrimSpace(tail), soPick(dataview, []string{"WHERE", "SORT", "GROUP BY", "LIMIT"}, []string{"WHERE", "GROUP BY", "ORDER BY", "LIMIT"})
	for i, kw := range clauses {
		p, rest := cutClause(rem, kw, clauses[i+1:])
		if p == "" {
			continue
		}
		rem = rest
		switch kw {
		case "WHERE":
			for _, item := range splitRespectQuotes(p, " AND ", true) {
				f, fErr := parseWhereFilter(item, dataview)
				if fErr != nil {
					return fErr
				}
				ast.Filters = append(ast.Filters, f)
			}
		case "GROUP BY":
			ast.Groups = append(ast.Groups, slices.DeleteFunc(splitRespectQuotes(p, ",", false), func(s string) bool { return strings.TrimSpace(s) == "" })...)
		case "ORDER BY", "SORT":
			for _, item := range splitRespectQuotes(p, ",", false) {
				if f := strings.Fields(item); len(f) > 0 {
					ast.Sorts = append(ast.Sorts, domain.QuerySort{Property: f[0], Direction: soPick(len(f) > 1 && strings.EqualFold(f[1], "DESC"), domain.SortDesc, domain.SortAsc)})
				}
			}
		case "LIMIT":
			limit, lErr := strconv.Atoi(strings.Fields(p)[0])
			soGuard(lErr == nil && limit >= 0, "sql_parse_failed", "LIMIT must be a non-negative integer", "For example, LIMIT 20")
			ast.Limit = limit
		}
	}
	soGuard(strings.TrimSpace(rem) == "", soPick(dataview, "dataview_unsupported_clause", "sql_unsupported_clause"), soPick(dataview, "Dataview query has unsupported trailing syntax: ", "Pinax SQL has unsupported trailing syntax: ")+rem, soPick(dataview, "Use WHERE, SORT, GROUP BY, and LIMIT", "Use SELECT ... FROM notes WHERE ... ORDER BY ... LIMIT ..."))
	return nil
}
func parseWhereFilter(item string, dataview bool) (f domain.QueryFilter, err error) {
	defer soCatch(&err)
	item = strings.TrimSpace(item)
	if dataview && strings.HasPrefix(strings.ToLower(item), "contains(") && strings.HasSuffix(item, ")") {
		args := splitRespectQuotes(item[9:len(item)-1], ",", false)
		soGuard(len(args) == 2, "dataview_parse_failed", "contains() expects property and value", "For example, WHERE contains(tags, \"pinax\")")
		return domain.QueryFilter{Property: strings.TrimSpace(args[0]), Operator: domain.QueryOperatorContains, Value: unquote(args[1])}, nil
	}
	fs := strings.Fields(item)
	if len(fs) >= 2 && strings.EqualFold(fs[0], "EXISTS") {
		soGuard(len(fs) == 2, "sql_parse_failed", "EXISTS condition accepts exactly one property", "For example, EXISTS due")
		return domain.QueryFilter{Property: fs[1], Operator: domain.QueryOperatorExists}, nil
	}
	soGuard(len(fs) >= 3, "sql_parse_failed", "WHERE condition is incomplete: "+item, "For example, status = \"active\"")
	if strings.EqualFold(fs[1], "IS") {
		if len(fs) == 3 && strings.EqualFold(fs[2], "EMPTY") {
			return domain.QueryFilter{Property: fs[0], Operator: domain.QueryOperatorIsEmpty}, nil
		}
		soGuard(len(fs) == 4 && strings.EqualFold(fs[2], "NOT") && strings.EqualFold(fs[3], "EMPTY"), "sql_parse_failed", "IS condition is unsupported: "+item, "Use IS EMPTY or IS NOT EMPTY")
		return domain.QueryFilter{Property: fs[0], Operator: domain.QueryOperatorIsNotEmpty}, nil
	}
	op, valStr := domain.QueryOperator(strings.ToUpper(fs[1])), strings.Join(fs[2:], " ")
	if op == domain.QueryOperatorIn {
		raw := strings.TrimSpace(valStr)
		soGuard(strings.HasPrefix(raw, "(") && strings.HasSuffix(raw, ")"), "sql_parse_failed", "IN values must be enclosed in parentheses", "For example, status IN (\"active\", \"done\")")
		vals := slices.DeleteFunc(splitRespectQuotes(strings.TrimSpace(raw[1:len(raw)-1]), ",", false), func(s string) bool { return unquote(s) == "" })
		for i, v := range vals {
			vals[i] = unquote(v)
		}
		soGuard(len(vals) > 0, "sql_parse_failed", "IN values cannot be empty", "For example, status IN (\"active\", \"done\")")
		return domain.QueryFilter{Property: fs[0], Operator: op, Value: vals}, nil
	}
	soGuard(slices.Contains([]domain.QueryOperator{domain.QueryOperatorEquals, domain.QueryOperatorNotEqual, domain.QueryOperatorContains, domain.QueryOperatorLike, domain.QueryOperatorGT, domain.QueryOperatorGTE, domain.QueryOperatorLT, domain.QueryOperatorLTE}, op), "sql_unsupported_operator", "WHERE operator is not supported: "+fs[1], "Use =, !=, >, >=, <, <=, IN, EXISTS, IS EMPTY, CONTAINS, or LIKE")
	return domain.QueryFilter{Property: fs[0], Operator: op, Value: unquote(valStr)}, nil
}
func cutClause(text, clause string, next []string) (string, string) {
	trimmed := strings.TrimSpace(text)
	start, ok := clauseContentStart(trimmed, clause)
	if !ok {
		return "", trimmed
	}
	body, end := trimmed[start:], len(trimmed)-start
	for _, n := range next {
		if idx := indexClauseKeyword(body, n); idx >= 0 && idx < end {
			end = idx
		}
	}
	return strings.TrimSpace(body[:end]), strings.TrimSpace(body[end:])
}
func clauseContentStart(text, clause string) (int, bool) {
	rem := text
	for idx, part := range strings.Fields(clause) {
		if idx > 0 {
			trimmed := strings.TrimLeft(rem, " \n\r\t")
			if len(trimmed) == len(rem) {
				return 0, false
			}
			rem = trimmed
		}
		if len(rem) < len(part) || !strings.EqualFold(rem[:len(part)], part) {
			return 0, false
		}
		rem = rem[len(part):]
	}
	after := strings.TrimLeft(rem, " \n\r\t")
	return len(text) - len(after), len(after) < len(rem)
}
func indexClauseKeyword(text, clause string) int {
	inQuote := false
	for i := 0; i < len(text); i++ {
		if text[i] == '"' {
			inQuote = !inQuote
		} else if !inQuote && (i == 0 || strings.ContainsRune(" \n\r\t", rune(text[i-1]))) {
			if _, ok := clauseContentStart(text[i:], clause); ok {
				return i
			}
		}
	}
	return -1
}
func splitRespectQuotes(value, sep string, caseInsensitive bool) (out []string) {
	start, inQuote, hay := 0, false, soPick(caseInsensitive, strings.ToUpper(value), value)
	for i := range len(value) {
		if value[i] == '"' {
			inQuote = !inQuote
		} else if !inQuote && strings.HasPrefix(hay[i:], sep) {
			out, start = append(out, strings.TrimSpace(value[start:i])), i+len(sep)
		}
	}
	return append(out, strings.TrimSpace(value[start:]))
}
func splitFirst(value string) (string, string) {
	if f := strings.Fields(value); len(f) > 0 {
		return f[0], strings.TrimSpace(strings.TrimPrefix(value, f[0]))
	}
	return "", ""
}
func unquote(v string) string { return strings.Trim(strings.TrimSpace(v), "\"") }

func ComputeFacets(items []noteindex.ResultItem) *SearchFacets {
	counts := [6]map[string]int{{}, {}, {}, {}, {}, {}}
	for _, item := range items {
		for _, tag := range CleanTags(item.Note.Tags) {
			counts[0][tag]++
		}
		counts[1][nonEmptyOr(item.Note.Kind, "-")]++
		counts[2][nonEmptyOr(item.Note.Status, "-")]++
		counts[3][nonEmptyOr(item.Note.Folder, "-")]++
		counts[4][nonEmptyOr(item.Trust, domain.TrustTierOf(nil))]++
		counts[5][nonEmptyOr(item.Fresh, domain.FreshnessFresh)]++
	}
	sorted := func(m map[string]int) []SearchFacet {
		out := make([]SearchFacet, 0, len(m))
		for v, c := range m {
			out = append(out, SearchFacet{v, c})
		}
		slices.SortStableFunc(out, func(a, b SearchFacet) int {
			return cmp.Or(cmp.Compare(b.Count, a.Count), cmp.Compare(a.Value, b.Value))
		})
		return out
	}
	return &SearchFacets{sorted(counts[0]), sorted(counts[1]), sorted(counts[2]), sorted(counts[3]), sorted(counts[4]), sorted(counts[5])}
}
func ValidateVersionAware(req Request) (err error) {
	defer soCatch(&err)
	soGuard(strings.TrimSpace(req.At) == "" || strings.TrimSpace(req.At) == "HEAD", "version_query_unsupported", "search --at currently only supports HEAD", "Use pinax search <query> --at HEAD or remove --at")
	soGuard(strings.TrimSpace(req.Revision) == "", domain.ErrorCodeVersionReadUnavailable, "Current version backend does not support reading historical projections by revision", "Use pinax version snapshot first or remove --revision")
	soGuard(strings.TrimSpace(req.ChangedSince) == "", "changed_since_unavailable", "Current index has not cached changed-since historical projections", "Run pinax index sync first or remove --changed-since")
	return nil
}
func ValidateDateFilters(req Request) error {
	for _, v := range []string{req.CreatedAfter, req.UpdatedAfter} {
		if _, err := ParseUserDate(v); strings.TrimSpace(v) != "" && err != nil {
			return cmdErr("invalid_date_filter", "Date filter is invalid", "Use YYYY-MM-DD or an RFC3339 timestamp, for example 2026-01-01")
		}
	}
	return nil
}
func ValidateTrustFilters(req Request) (err error) {
	defer soCatch(&err)
	v, s := strings.TrimSpace(req.Trust), strings.TrimSpace(req.Stale)
	soGuard(v == "" || slices.Contains([]string{domain.TrustTierUnverified, domain.TrustTierMachine, domain.TrustTierHuman}, v), "invalid_trust_filter", "trust filter is invalid", "Use --trust unverified, --trust machine, or --trust human")
	soGuard(s == "" || slices.Contains([]string{"include", "only", "exclude"}, s), "invalid_stale_filter", "stale filter is invalid", "Use --stale include, --stale only, or --stale exclude")
	return nil
}
func LazyIndexAllowed(req Request, status noteindex.Status, notes []domain.Note) bool {
	return NormalizedLazyIndex(req.LazyIndex) != "off" && !req.AllowStale && (status.Status == "missing" || status.Status == "stale") && len(notes) <= 10000
}
func NormalizedEngine(v string) string    { return normChoice(v, "auto", "index", "native") }
func NormalizedLazyIndex(v string) string { return normChoice(v, "auto", "off", "sync") }
func NormalizedSort(v string) string {
	return normChoice(v, "relevance", "updated", "created", "title", "path")
}
func NormalizedTrustFilter(v string) string { return strings.TrimSpace(v) }
func NormalizedStaleFilter(v string) string { return normChoice(v, "include", "only", "exclude") }
func searchTrustAware(req Request) bool {
	return req.TrustAware || req.Facets || NormalizedTrustFilter(req.Trust) != "" || NormalizedStaleFilter(req.Stale) != "include"
}
func BuildIndexRequest(req Request, lf LinkTargetFilter) noteindex.SearchRequest {
	return noteindex.SearchRequest{Query: req.Query, Tags: CleanTags(req.Tags), Group: req.Group, Folder: req.Folder, Kind: req.Kind, Status: req.Status, CreatedAfter: req.CreatedAfter, UpdatedAfter: req.UpdatedAfter, HasAttachment: req.HasAttachment, Limit: soPick(lf.Active || req.Facets, 0, req.Limit), Sort: NormalizedSort(req.Sort), IncludeTrustSignals: searchTrustAware(req)}
}
func finalizeResult(req Request, engine, indexStatus, indexLoaded string, items []noteindex.ResultItem, lf LinkTargetFilter) Result {
	var facets *SearchFacets
	if req.Facets {
		facets = ComputeFacets(items)
	}
	if searchTrustAware(req) {
		wantTrust, wantStale := NormalizedTrustFilter(req.Trust), NormalizedStaleFilter(req.Stale)
		items = slices.DeleteFunc(slices.Clone(items), func(it noteindex.ResultItem) bool {
			isStale := strings.TrimSpace(it.Fresh) == domain.FreshnessStale
			return (wantTrust != "" && nonEmptyOr(it.Trust, domain.TrustTierOf(nil)) != wantTrust) || (wantStale == "only" && !isStale) || (wantStale == "exclude" && isStale)
		})
	}
	total := len(items)
	if req.Limit > 0 && len(items) > req.Limit {
		items = items[:req.Limit]
	}
	notes := make([]domain.Note, len(items))
	for i, item := range items {
		notes[i] = item.Note
	}
	return Result{engine, indexStatus, indexLoaded, total, len(items), notes, items, nil, lf.Status, lf.Matches, lf.Candidates, NormalizedLazyIndex(req.LazyIndex), false, facets}
}
func ResultFromIndex(req Request, indexLoaded string, result noteindex.SearchResult, lf LinkTargetFilter) Result {
	if lf.Active {
		result.Results = slices.DeleteFunc(slices.Clone(result.Results), func(it noteindex.ResultItem) bool { return !lf.SourcePath[it.Note.Path] })
		if req.Limit > 0 && len(result.Results) > req.Limit {
			result.Results = result.Results[:req.Limit]
		}
	}
	return finalizeResult(req, result.Engine, result.IndexStatus, indexLoaded, result.Results, lf)
}
func ResultFromFallback(req Request, engine string, notes []domain.Note, indexStatus string, lf LinkTargetFilter) Result {
	filtered := FilterNotes(notes, req)
	if lf.Active {
		filtered = slices.DeleteFunc(filtered, func(n domain.Note) bool { return !lf.SourcePath[n.Path] })
	}
	sortMode := NormalizedSort(req.Sort)
	slices.SortFunc(filtered, func(a, b domain.Note) int {
		switch sortMode {
		case "title":
			return cmp.Or(cmp.Compare(a.Title, b.Title), cmp.Compare(a.Path, b.Path))
		case "created":
			return noteTimeCmp(a.CreatedAt, b.CreatedAt, a.Path, b.Path)
		case "updated":
			return noteTimeCmp(a.UpdatedAt, b.UpdatedAt, a.Path, b.Path)
		}
		return cmp.Compare(a.Path, b.Path)
	})
	items, now, trust := make([]noteindex.ResultItem, len(filtered)), time.Now().UTC(), searchTrustAware(req)
	for i, n := range filtered {
		items[i] = noteindex.ResultItem{Note: n, Score: 1, MatchedFields: []string{engine}, Snippet: FirstSnippet(n.Body, req.Query)}
		if trust {
			items[i].Trust, items[i].Fresh = domain.TrustTierOf(n.Trust), domain.FreshnessOf(n.Trust, now)
		}
	}
	return finalizeResult(req, engine, indexStatus, "", items, lf)
}
func Projection(req Request, result Result, shellQuote func(string) string) domain.Projection {
	p := domain.NewProjection("note.search", "Search completed.")
	p.Facts["matches"], p.Facts["total"], p.Facts["returned"], p.Facts["engine"], p.Facts["engine_requested"], p.Facts["lazy_index"], p.Facts["sort"] = fmt.Sprint(result.Returned), fmt.Sprint(result.Total), fmt.Sprint(result.Returned), result.Engine, NormalizedEngine(req.Engine), NormalizedLazyIndex(req.LazyIndex), NormalizedSort(req.Sort)
	for i, pairs := 0, []string{"index_status", result.IndexStatus, "index_loaded", result.IndexLoaded, "filter.tag", strings.Join(CleanTags(req.Tags), ","), "filter.group", req.Group, "filter.folder", req.Folder, "filter.kind", req.Kind, "filter.status", req.Status, "filter.created_after", req.CreatedAfter, "filter.updated_after", req.UpdatedAfter, "filter.link_target", req.LinkTarget, "filter.trust", NormalizedTrustFilter(req.Trust), "lazy_index.deferred", soPick(result.LazyIndexDeferred, "true", ""), "filter.has_attachment", soPick(req.HasAttachment, "true", ""), "filter.stale", soPick(NormalizedStaleFilter(req.Stale) != "include", NormalizedStaleFilter(req.Stale), "")}; i+1 < len(pairs); i += 2 {
		if pairs[i+1] != "" {
			p.Facts[pairs[i]] = pairs[i+1]
		}
	}
	if result.LinkTargetStatus != "" {
		p.Facts["link_target.status"], p.Facts["link_target.matches"] = result.LinkTargetStatus, fmt.Sprint(result.LinkTargetMatches)
		if len(result.LinkTargetCandidates) > 0 {
			p.Facts["link_target.candidates"] = fmt.Sprint(len(result.LinkTargetCandidates))
		}
	}
	if result.Engine == "index" && result.IndexStatus == "stale" {
		p.Status, p.Actions = "partial", []domain.Action{{Name: "index_rebuild", Command: fmt.Sprintf("pinax index rebuild --vault %s", shellQuote(req.VaultPath))}}
	}
	contexts := make([]domain.AgentContext, 0, len(result.Results))
	for _, item := range result.Results {
		n, ev := item.Note, []string{}
		title, cid := nonEmptyOr(n.Title, n.Path), nonEmptyOr(n.ID, n.Path)
		snippets := soPick(strings.TrimSpace(item.Snippet) != "", []domain.AgentContextSnippet{{Kind: "match", Text: item.Snippet, Source: n.Path}}, nil)
		if n.ID != "" {
			ev = append(ev, "note_id:"+n.ID)
		}
		if n.Path != "" {
			ev = append(ev, n.Path)
		}
		contexts = append(contexts, domain.AgentContext{SchemaVersion: domain.AgentContextSchemaVersion, ContextID: "search_result:" + cid, SourceKind: "search_result", DisplayTitle: title, Refs: []domain.AgentContextRef{{Kind: "note", ID: n.ID, Path: n.Path, Title: title}}, Snippets: snippets, Evidence: append(ev, item.MatchedFields...), BodyExposure: "snippet", Actions: []domain.Action{{Name: "read", Command: fmt.Sprintf("pinax note read %s --display card --vault %s --json", shellQuote(title), shellQuote(req.VaultPath))}}})
	}
	result.AgentContexts = contexts
	p.Data = result
	return p
}
func BuildLinkTargetFilter(notes []domain.Note, target string, buildGraph LinkGraphBuilder) (lf LinkTargetFilter, err error) {
	if target == "" {
		return
	} else if target = strings.TrimSpace(target); target == "" {
		return lf, cmdErr("invalid_link_filter", "link target filter cannot be empty", "Provide a note_id, path, title, or unresolved raw target")
	}
	matched, cands, ambiguous := resolveLinkTargetNote(notes, target)
	if ambiguous {
		paths := make([]string, len(cands))
		for i, c := range cands {
			paths[i] = c.Path
		}
		return lf, cmdErr("link_target_ambiguous", "link target matched multiple candidate notes", "Retry with a note_id or full path; candidates: "+strings.Join(paths, ","))
	}
	lf = LinkTargetFilter{true, "raw", map[string]bool{}, 0, cands}
	for sourcePath, links := range buildGraph(notes) {
		for _, l := range links {
			hit := soPick(matched.Path != "", l.Status == string(domain.LinkStatusResolved) && (l.TargetNoteID == matched.ID || l.TargetPath == matched.Path || strings.EqualFold(l.TargetTitle, matched.Title)), strings.EqualFold(l.Target, target) || strings.EqualFold(l.TargetRaw, target))
			if hit {
				lf.SourcePath[sourcePath], lf.Matches = true, lf.Matches+1
				if l.Status == string(domain.LinkStatusResolved) {
					lf.Status = "resolved"
				} else if lf.Status == "raw" && (l.Status == string(domain.LinkStatusBroken) || l.Status == string(domain.LinkStatusAmbiguous)) {
					lf.Status = l.Status
				}
			}
		}
	}
	return lf, nil
}
func FilterNotes(notes []domain.Note, req Request) []domain.Note {
	wantTags := CleanTags(req.Tags)
	return slices.DeleteFunc(slices.Clone(notes), func(n domain.Note) bool {
		if (req.Status != "discarded" && n.Status == "discarded") || (req.Group != "" && n.Project != req.Group) || (req.Folder != "" && n.Folder != req.Folder) || (req.Kind != "" && n.Kind != req.Kind) || (req.Status != "" && n.Status != req.Status) || (req.CreatedAfter != "" && !noteTimestampAfterOrEqual(n.CreatedAt, req.CreatedAfter)) || (req.UpdatedAfter != "" && !noteTimestampAfterOrEqual(n.UpdatedAt, req.UpdatedAfter)) {
			return true
		}
		noteTags := CleanTags(n.Tags)
		return slices.ContainsFunc(wantTags, func(t string) bool { return !slices.Contains(noteTags, t) })
	})
}
func CleanTags(tags []string) []string {
	seen, cleaned := map[string]bool{}, make([]string, 0, len(tags))
	for _, tag := range tags {
		for _, p := range strings.Split(tag, ",") {
			if p = strings.TrimPrefix(strings.TrimSpace(p), "#"); p != "" && !seen[p] {
				seen[p], cleaned = true, append(cleaned, p)
			}
		}
	}
	return cleaned
}
func FirstSnippet(body, query string) string {
	if body = strings.TrimSpace(body); body == "" {
		return ""
	}
	runes := []rune(body)
	if q := strings.ToLower(strings.TrimSpace(query)); q != "" {
		if idx := strings.Index(strings.ToLower(body), q); idx >= 0 {
			m := utf8.RuneCountInString(strings.ToLower(body)[:idx])
			return strings.TrimSpace(string(runes[max(0, m-30):min(len(runes), m+utf8.RuneCountInString(q)+60)]))
		}
	}
	return string(runes[:min(len(runes), 120)])
}
func ParseUserDate(value string) (time.Time, error) {
	if t, err := time.Parse(time.RFC3339, strings.TrimSpace(value)); err == nil {
		return t, nil
	}
	return time.Parse("2006-01-02", strings.TrimSpace(value))
}
func noteTimeCmp(a, b, pathA, pathB string) int {
	at, aErr := ParseUserDate(a)
	bt, bErr := ParseUserDate(b)
	return soPick(aErr != nil || bErr != nil || at.Equal(bt), cmp.Compare(pathA, pathB), cmp.Compare(bt.UnixNano(), at.UnixNano()))
}
func resolveLinkTargetNote(notes []domain.Note, target string) (domain.Note, []domain.NoteLinkCandidate, bool) {
	clean := filepath.ToSlash(filepath.Clean(target))
	clean = soPick(clean == ".", target, clean)
	var pathNote, titleNote domain.Note
	var titleCands []domain.NoteLinkCandidate
	for _, n := range notes {
		if n.ID != "" && strings.EqualFold(n.ID, target) {
			return n, []domain.NoteLinkCandidate{{Path: n.Path, Title: n.Title, NoteID: n.ID}}, false
		}
		if pathNote.Path == "" && (n.Path == clean || strings.TrimPrefix(n.Path, "notes/") == clean) {
			pathNote = n
		}
		if strings.EqualFold(n.Title, target) {
			titleNote, titleCands = n, append(titleCands, domain.NoteLinkCandidate{Path: n.Path, Title: n.Title, NoteID: n.ID})
		}
	}
	if pathNote.Path != "" {
		return pathNote, []domain.NoteLinkCandidate{{Path: pathNote.Path, Title: pathNote.Title, NoteID: pathNote.ID}}, false
	}
	if len(titleCands) != 1 {
		return domain.Note{}, titleCands, len(titleCands) > 1
	}
	return titleNote, titleCands, false
}
func noteTimestampAfterOrEqual(value, boundary string) bool {
	vt, vErr := ParseUserDate(value)
	bt, bErr := ParseUserDate(boundary)
	return vErr == nil && bErr == nil && (vt.Equal(bt) || vt.After(bt))
}
