package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/ui"
	toml "github.com/pelletier/go-toml/v2"
	"github.com/pelletier/go-toml/v2/unstable"
)

// TOMLKV represents a single ordered key-value pair inside a managed TOML table section.
type TOMLKV struct {
	Key   string
	Value any
}

// TOMLPatchOp describes one declarative TOML mutation (either a scalar key or an entire table section).
type TOMLPatchOp struct {
	Path       []string // Decoded TOML key path segments (e.g. []string{"model_providers", "custom"})
	DotPath    string   // Manifest v2 dotted path (defaults to strings.Join(Path, "."))
	DefaultKey string   // Logical DefaultRule key when Policy == PolicySetIfAbsent
	Policy     string   // PolicyOverwrite or PolicySetIfAbsent
	Value      any      // Scalar value when !IsSection
	IsSection  bool     // True when managing an entire [table] block
	SectionKV  []TOMLKV // Deterministic ordered key-values when IsSection == true
}

func (op TOMLPatchOp) dotPath() string {
	if strings.TrimSpace(op.DotPath) != "" {
		return op.DotPath
	}
	return strings.Join(op.Path, ".")
}

func (op TOMLPatchOp) defaultKey() string {
	if strings.TrimSpace(op.DefaultKey) != "" {
		return op.DefaultKey
	}
	return op.dotPath()
}

// TOMLPatchResult captures the losslessly patched TOML bytes and Manifest v2 tracking records.
type TOMLPatchResult struct {
	Data            []byte
	ManagedEntries  []ManagedEntry
	AppliedDefaults []string
}

// TOMLRestoreAction describes the planned action for one TOML file during two-phase restore.
type TOMLRestoreAction string

const (
	TOMLRestoreSnapshot TOMLRestoreAction = "snapshot"
	TOMLRestoreDelete   TOMLRestoreAction = "delete"
	TOMLRestoreSurgical TOMLRestoreAction = "surgical"
	TOMLRestoreNoop     TOMLRestoreAction = "noop"
)

// TOMLRestorePlan is the pre-checked Phase 1 plan for restoring a single TOML file.
type TOMLRestorePlan struct {
	BackupKey      string
	TargetPath     string
	Private        bool
	Action         TOMLRestoreAction
	Data           []byte
	SkippedEntries []string
}

type tomlExprSpan struct {
	kind       unstable.Kind
	section    []string
	secIsArray bool
	key        []string
	fullKey    []string
	valKind    unstable.Kind
	lineStart  int
	lineEnd    int
	valStart   int
	valEnd     int
}

type tomlByteEdit struct {
	start int
	end   int
	order int
	repl  []byte
}

// ParseTOMLDoc checks for UTF-16 BOM, strips any leading UTF-8 BOM, and parses raw as a TOML document map.
func ParseTOMLDoc(raw []byte, displayName string) (map[string]any, error) {
	if err := CheckUTF16BOM(raw, displayName); err != nil {
		return nil, err
	}
	cleaned := bytes.TrimSpace(StripUTF8BOM(raw))
	if len(cleaned) == 0 {
		return map[string]any{}, nil
	}
	var doc map[string]any
	if err := toml.Unmarshal(cleaned, &doc); err != nil {
		return nil, &ui.UserError{
			Title: fmt.Sprintf("现有 %s 格式损坏，无法安全合并", displayName),
			Cause: fmt.Sprintf("解析 %s 失败：%v", displayName, err),
			Fix:   []string{fmt.Sprintf("请检查或备份后移走现有的 %s 文件，再重试。", displayName)},
			Err:   err,
		}
	}
	if doc == nil {
		doc = map[string]any{}
	}
	return doc, nil
}

// GetTOMLPath looks up a dotted key path in doc, returning a UserError if an intermediate node is not a table.
func GetTOMLPath(doc map[string]any, dotPath string) (any, bool, error) {
	segs := parseManagedDotPath(dotPath)
	if len(segs) == 0 {
		return nil, false, fmt.Errorf("无效的 TOML 路径：%q", dotPath)
	}
	return GetTOMLPathSegments(doc, segs)
}

// GetTOMLPathSegments looks up a structured segment slice in doc, failing closed on intermediate type conflicts.
func GetTOMLPathSegments(doc map[string]any, parts []string) (any, bool, error) {
	if len(parts) == 0 {
		return nil, false, errors.New("TOML 路径不能为空")
	}
	cur := doc
	for i := 0; i < len(parts)-1; i++ {
		if cur == nil {
			return nil, false, nil
		}
		next, exists := cur[parts[i]]
		if !exists {
			return nil, false, nil
		}
		nextMap, ok := next.(map[string]any)
		if !ok || nextMap == nil {
			prefix := strings.Join(parts[:i+1], ".")
			return nil, false, &ui.UserError{
				Title: fmt.Sprintf("配置节点 %s 类型冲突，已停止自动修改", prefix),
				Cause: fmt.Sprintf("现有 config.toml 中的 %s 不是标准表结构，无法安全读写 %s。", prefix, strings.Join(parts, ".")),
				Fix:   []string{"请检查现有 config.toml 结构后重试，或备份后移除异常节点。"},
			}
		}
		cur = nextMap
	}
	if cur == nil {
		return nil, false, nil
	}
	val, exists := cur[parts[len(parts)-1]]
	return val, exists, nil
}

// parseManagedDotPath decodes a manifest dotted path into TOML key segments using unstable.Parser
// (supporting both standard bare dotted paths like "model_providers.custom" and quoted segments).
func parseManagedDotPath(dotPath string) []string {
	trimmed := strings.TrimSpace(dotPath)
	if trimmed == "" {
		return nil
	}
	var p unstable.Parser
	p.Reset([]byte(trimmed + " = 1\n"))
	if p.NextExpression() {
		e := p.Expression()
		if e.Kind == unstable.KeyValue && p.Error() == nil {
			var segs []string
			it := e.Key()
			for it.Next() {
				segs = append(segs, string(it.Node().Data))
			}
			if len(segs) > 0 {
				return segs
			}
		}
	}
	parts := strings.Split(trimmed, ".")
	for _, s := range parts {
		if s == "" {
			return nil
		}
	}
	return parts
}

func detectTOMLFormat(raw []byte) (clean []byte, hadBOM bool, nl string) {
	hadBOM = bytes.HasPrefix(raw, utf8BOM)
	clean = StripUTF8BOM(raw)
	crlfCount := bytes.Count(clean, []byte("\r\n"))
	totalLF := bytes.Count(clean, []byte("\n"))
	lfOnly := totalLF - crlfCount
	if crlfCount > 0 && crlfCount >= lfOnly {
		nl = "\r\n"
	} else {
		nl = "\n"
	}
	return clean, hadBOM, nl
}

func lineBoundsAt(data []byte, startOff, endOff int) (lineStart, lineEnd int) {
	if startOff < 0 {
		startOff = 0
	}
	if startOff > len(data) {
		startOff = len(data)
	}
	if endOff < startOff {
		endOff = startOff
	}
	if endOff > len(data) {
		endOff = len(data)
	}
	lineStart = startOff
	for lineStart > 0 && data[lineStart-1] != '\n' {
		lineStart--
	}
	lineEnd = endOff
	for lineEnd < len(data) && data[lineEnd] != '\n' {
		lineEnd++
	}
	if lineEnd < len(data) && data[lineEnd] == '\n' {
		lineEnd++
	}
	return lineStart, lineEnd
}

// scanTOMLSpans scans UTF-8-BOM-stripped TOML bytes with pelletier/go-toml/v2/unstable.Parser,
// enforcing all 6 v2.4.3 AST invariants:
//  1. Table/ArrayTable e.Raw is 0..0 -> derive header line bounds from firstKey..lastKey + optional e.Next() comment.
//  2. Array/InlineTable e.Value().Raw is 0..0 -> use parent KeyValue.Raw for line deletion, Value().Raw only for scalars.
//  3. Trailing inline comments live on e.Next(), not p.NextExpression().
//  4. Leading UTF-8 BOM is stripped before p.Reset by caller.
//  5. Section deletion stops at last KeyValue.lineEnd so standalone comments above subsequent tables survive.
//  6. Semantic validation is enforced separately via toml.Unmarshal (ValidateTOML).
func scanTOMLSpans(clean []byte) ([]tomlExprSpan, error) {
	var p unstable.Parser
	p.KeepComments = true
	p.Reset(clean)

	var spans []tomlExprSpan
	var curSec []string
	curIsArr := false

	for p.NextExpression() {
		e := p.Expression()
		switch e.Kind {
		case unstable.Comment:
			continue
		case unstable.Table, unstable.ArrayTable:
			var path []string
			firstOff, lastEnd := -1, -1
			it := e.Key()
			for it.Next() {
				kn := it.Node()
				path = append(path, string(kn.Data))
				if firstOff < 0 {
					firstOff = int(kn.Raw.Offset)
				}
				lastEnd = int(kn.Raw.Offset + kn.Raw.Length)
			}
			if firstOff < 0 {
				continue
			}
			if next := e.Next(); next != nil && next.Kind == unstable.Comment {
				lastEnd = int(next.Raw.Offset + next.Raw.Length)
			}
			ls, le := lineBoundsAt(clean, firstOff, lastEnd)
			curSec = slices.Clone(path)
			curIsArr = (e.Kind == unstable.ArrayTable)
			spans = append(spans, tomlExprSpan{
				kind:       e.Kind,
				section:    curSec,
				secIsArray: curIsArr,
				key:        curSec,
				fullKey:    curSec,
				lineStart:  ls,
				lineEnd:    le,
			})
		case unstable.KeyValue:
			var kpath []string
			it := e.Key()
			for it.Next() {
				kpath = append(kpath, string(it.Node().Data))
			}
			v := e.Value()
			endOff := int(e.Raw.Offset + e.Raw.Length)
			if next := e.Next(); next != nil && next.Kind == unstable.Comment {
				endOff = int(next.Raw.Offset + next.Raw.Length)
			}
			ls, le := lineBoundsAt(clean, int(e.Raw.Offset), endOff)
			full := make([]string, 0, len(curSec)+len(kpath))
			full = append(full, curSec...)
			full = append(full, kpath...)
			valStart, valEnd := 0, 0
			if v != nil && v.Kind != unstable.Array && v.Kind != unstable.InlineTable {
				valStart = int(v.Raw.Offset)
				valEnd = int(v.Raw.Offset + v.Raw.Length)
			}
			valKind := unstable.Invalid
			if v != nil {
				valKind = v.Kind
			}
			spans = append(spans, tomlExprSpan{
				kind:       unstable.KeyValue,
				section:    slices.Clone(curSec),
				secIsArray: curIsArr,
				key:        kpath,
				fullKey:    full,
				valKind:    valKind,
				lineStart:  ls,
				lineEnd:    le,
				valStart:   valStart,
				valEnd:     valEnd,
			})
		}
	}
	return spans, p.Error()
}

func isPathPrefixOrEqual(prefix, full []string) bool {
	if len(prefix) > len(full) {
		return false
	}
	return slices.Equal(prefix, full[:len(prefix)])
}

// hasInlineOrDottedConflictForTable reports whether spans contains an inline-table or ancestor
// dotted-key definition that TOML 1.0 forbids reopening/extending via a standard [tablePath] header.
func hasInlineOrDottedConflictForTable(spans []tomlExprSpan, tablePath []string) bool {
	if len(tablePath) == 0 {
		return false
	}
	for _, s := range spans {
		if s.kind != unstable.KeyValue || s.secIsArray {
			continue
		}
		if s.valKind == unstable.InlineTable && isPathPrefixOrEqual(s.fullKey, tablePath) {
			return true
		}
		if len(s.section) < len(tablePath) && isPathPrefixOrEqual(tablePath, s.fullKey) {
			return true
		}
	}
	return false
}

func findExplicitTableSpan(spans []tomlExprSpan, tablePath []string) int {
	for i, s := range spans {
		if s.kind == unstable.Table && !s.secIsArray && slices.Equal(s.section, tablePath) {
			return i
		}
	}
	return -1
}

func findScalarKeyValueSpan(spans []tomlExprSpan, fullPath []string) int {
	for i, s := range spans {
		if s.kind == unstable.KeyValue && !s.secIsArray && slices.Equal(s.fullKey, fullPath) {
			return i
		}
	}
	return -1
}

// tableLastKVEnd returns the lineEnd of the last KeyValue belonging directly to spans[tableIdx]
// (stopping before the next Table/ArrayTable header), or spans[tableIdx].lineEnd if empty.
// Ending at the last KeyValue preserves standalone user comments placed right above the next section.
func tableLastKVEnd(spans []tomlExprSpan, tableIdx int) int {
	end := spans[tableIdx].lineEnd
	for k := tableIdx + 1; k < len(spans); k++ {
		if spans[k].kind == unstable.Table || spans[k].kind == unstable.ArrayTable {
			break
		}
		if spans[k].kind == unstable.KeyValue {
			end = spans[k].lineEnd
		}
	}
	return end
}

// PatchTOML losslessly applies ops to original TOML bytes while preserving comments,
// unrelated tables/arrays/multiline strings, leading UTF-8 BOM, and dominant CRLF/LF line endings.
func PatchTOML(original []byte, displayName string, ops []TOMLPatchOp, prevRecord *FileBackupRecord) (*TOMLPatchResult, error) {
	if strings.TrimSpace(displayName) == "" {
		displayName = "config.toml"
	}
	origDoc, err := ParseTOMLDoc(original, displayName)
	if err != nil {
		return nil, err
	}

	clean, hadBOM, nl := detectTOMLFormat(original)
	spans, err := scanTOMLSpans(clean)
	if err != nil {
		return nil, &ui.UserError{
			Title: fmt.Sprintf("现有 %s 格式损坏，无法安全合并", displayName),
			Cause: fmt.Sprintf("扫描 %s 语法结构失败：%v", displayName, err),
			Fix:   []string{fmt.Sprintf("请检查或备份后移走现有的 %s 文件，再重试。", displayName)},
			Err:   err,
		}
	}

	prevByPath := map[string]ManagedEntry{}
	if prevRecord != nil {
		for _, e := range prevRecord.ManagedEntries {
			prevByPath[e.Path] = e
		}
	}

	// Locate root insertion anchor: right after last root KeyValue; else right before first Table/ArrayTable; else EOF.
	lastRootKVEnd := -1
	firstTableStart := -1
	for _, s := range spans {
		if (s.kind == unstable.Table || s.kind == unstable.ArrayTable) && firstTableStart < 0 {
			firstTableStart = s.lineStart
		}
		if s.kind == unstable.KeyValue && !s.secIsArray && len(s.section) == 0 {
			lastRootKVEnd = s.lineEnd
		}
	}
	rootInsertOff := len(clean)
	hasExistingRootKVs := lastRootKVEnd >= 0
	if hasExistingRootKVs {
		rootInsertOff = lastRootKVEnd
	} else if firstTableStart >= 0 {
		rootInsertOff = firstTableStart
	}

	var edits []tomlByteEdit
	editOrder := 0
	nextOrder := func() int {
		editOrder++
		return editOrder
	}

	var newRootKeyLines []string
	var newRootSectionBlocks []string

	type appendedTableGroup struct {
		tablePath []string
		lines     []string
	}
	var appendedTables []*appendedTableGroup
	findOrAddAppendedTable := func(tp []string) *appendedTableGroup {
		for _, g := range appendedTables {
			if slices.Equal(g.tablePath, tp) {
				return g
			}
		}
		g := &appendedTableGroup{tablePath: slices.Clone(tp)}
		appendedTables = append(appendedTables, g)
		return g
	}

	type trackedOp struct {
		op             TOMLPatchOp
		applied        bool
		preExisted     bool
		sectionCreated bool
	}
	tracked := make([]trackedOp, 0, len(ops))

	for _, op := range ops {
		if len(op.Path) == 0 {
			return nil, errors.New("TOMLPatchOp.Path 不能为空")
		}
		if op.Policy != PolicyOverwrite && op.Policy != PolicySetIfAbsent {
			return nil, fmt.Errorf("不支持的托管策略 %q（路径 %s）", op.Policy, op.dotPath())
		}

		curVal, existsInDoc, err := GetTOMLPathSegments(origDoc, op.Path)
		if err != nil {
			return nil, err
		}

		if op.IsSection {
			if existsInDoc {
				if _, ok := curVal.(map[string]any); !ok {
					return nil, &ui.UserError{
						Title: fmt.Sprintf("检测到复杂 %s TOML 结构，已停止自动修改", op.dotPath()),
						Cause: fmt.Sprintf("现有 %s 中的 %s 不是标准表结构，无法安全写入配置。", displayName, op.dotPath()),
						Fix:   []string{fmt.Sprintf("请先检查并手动修正 %s 中的 %s 定义后重试。", displayName, op.dotPath())},
					}
				}
			}
			if hasInlineOrDottedConflictForTable(spans, op.Path) {
				return nil, &ui.UserError{
					Title: "检测到复杂内联表或点分键 TOML 配置，已停止自动修改",
					Cause: fmt.Sprintf("现有 %s 中使用了内联表或点分键定义 %s，为避免破坏原文件结构已拒绝猜测修改。", displayName, op.dotPath()),
					Fix:   []string{fmt.Sprintf("请手动将 %s 改为标准 [%s] 区块后重试。", op.dotPath(), formatTOMLPathHeader(op.Path))},
				}
			}
			if op.Policy == PolicySetIfAbsent && existsInDoc {
				tracked = append(tracked, trackedOp{op: op, applied: false, preExisted: true})
				continue
			}

			secBlock, err := renderTOMLSectionBlock(op.Path, op.SectionKV, nl)
			if err != nil {
				return nil, err
			}

			tIdx := findExplicitTableSpan(spans, op.Path)
			if tIdx >= 0 {
				delStart := spans[tIdx].lineStart
				delEnd := tableLastKVEnd(spans, tIdx)
				edits = append(edits, tomlByteEdit{
					start: delStart,
					end:   delEnd,
					order: nextOrder(),
					repl:  []byte(secBlock),
				})
			} else {
				newRootSectionBlocks = append(newRootSectionBlocks, strings.TrimSuffix(secBlock, nl))
			}
			tracked = append(tracked, trackedOp{
				op:             op,
				applied:        true,
				preExisted:     existsInDoc,
				sectionCreated: !existsInDoc,
			})
			continue
		}

		// Scalar key op (!op.IsSection).
		if op.Policy == PolicySetIfAbsent && existsInDoc {
			tracked = append(tracked, trackedOp{op: op, applied: false, preExisted: true})
			continue
		}

		formattedVal, err := formatTOMLScalar(op.Value)
		if err != nil {
			return nil, fmt.Errorf("格式化 TOML 值失败（%s）：%w", op.dotPath(), err)
		}
		leafKey := formatTOMLKeySegment(op.Path[len(op.Path)-1])
		kvLine := fmt.Sprintf("%s = %s", leafKey, formattedVal)

		if existsInDoc {
			if _, isMap := curVal.(map[string]any); isMap {
				return nil, &ui.UserError{
					Title: fmt.Sprintf("配置节点 %s 类型冲突，已停止自动修改", op.dotPath()),
					Cause: fmt.Sprintf("现有 %s 中的 %s 为表结构而非标量键值。", displayName, op.dotPath()),
					Fix:   []string{fmt.Sprintf("请检查并清理 %s 中的 %s 冲突定义后重试。", displayName, op.dotPath())},
				}
			}
			kvIdx := findScalarKeyValueSpan(spans, op.Path)
			if kvIdx < 0 || spans[kvIdx].valEnd <= spans[kvIdx].valStart {
				return nil, &ui.UserError{
					Title: fmt.Sprintf("检测到复杂 %s TOML 结构，已停止自动修改", op.dotPath()),
					Cause: fmt.Sprintf("现有 %s 中的 %s 使用了内联表或复杂数组格式，无法安全原地替换。", displayName, op.dotPath()),
					Fix:   []string{fmt.Sprintf("请将 %s 中的 %s 改为标准标量键值后重试。", displayName, op.dotPath())},
				}
			}
			edits = append(edits, tomlByteEdit{
				start: spans[kvIdx].valStart,
				end:   spans[kvIdx].valEnd,
				order: nextOrder(),
				repl:  []byte(formattedVal),
			})
			tracked = append(tracked, trackedOp{
				op:             op,
				applied:        true,
				preExisted:     true,
				sectionCreated: false,
			})
			continue
		}

		// Key does not yet exist in origDoc.
		tablePath := op.Path[:len(op.Path)-1]
		if len(tablePath) == 0 {
			newRootKeyLines = append(newRootKeyLines, kvLine)
			tracked = append(tracked, trackedOp{
				op:             op,
				applied:        true,
				preExisted:     false,
				sectionCreated: false,
			})
			continue
		}

		if hasInlineOrDottedConflictForTable(spans, tablePath) {
			return nil, &ui.UserError{
				Title: fmt.Sprintf("检测到复杂 [%s] TOML 结构，已停止自动修改", formatTOMLPathHeader(tablePath)),
				Cause: fmt.Sprintf("现有 %s 使用了内联表或点分键定义 %s 配置，无法在不破坏语法的前提下自动补充 %s。", displayName, formatTOMLPathHeader(tablePath), kvLine),
				Fix: []string{
					fmt.Sprintf("请手动将 %s 中的 %s 配置改为标准 [%s] 区块，或自行补充 %s 后重试。", displayName, formatTOMLPathHeader(tablePath), formatTOMLPathHeader(tablePath), kvLine),
				},
			}
		}

		tIdx := findExplicitTableSpan(spans, tablePath)
		if tIdx >= 0 {
			insertOff := tableLastKVEnd(spans, tIdx)
			prefix := ""
			if insertOff > 0 && clean[insertOff-1] != '\n' {
				prefix = nl
			}
			edits = append(edits, tomlByteEdit{
				start: insertOff,
				end:   insertOff,
				order: nextOrder(),
				repl:  []byte(prefix + kvLine + nl),
			})
			tracked = append(tracked, trackedOp{
				op:             op,
				applied:        true,
				preExisted:     false,
				sectionCreated: false,
			})
		} else {
			grp := findOrAddAppendedTable(tablePath)
			grp.lines = append(grp.lines, kvLine)
			tracked = append(tracked, trackedOp{
				op:             op,
				applied:        true,
				preExisted:     false,
				sectionCreated: true,
			})
		}
	}

	// Materialize root insertions (newly added root keys + newly added IsSection blocks).
	if len(newRootKeyLines) > 0 || len(newRootSectionBlocks) > 0 {
		var chunks []string
		if len(newRootKeyLines) > 0 {
			chunks = append(chunks, strings.Join(newRootKeyLines, nl))
		}
		chunks = append(chunks, newRootSectionBlocks...)
		rootPayload := strings.Join(chunks, nl+nl) + nl

		var prefix, suffix string
		if rootInsertOff > 0 {
			if clean[rootInsertOff-1] != '\n' {
				prefix = nl
				if !hasExistingRootKVs {
					prefix += nl
				}
			} else if !hasExistingRootKVs && !endsWithBlankLine(clean[:rootInsertOff]) {
				prefix = nl
			}
		}
		if rootInsertOff < len(clean) && !startsWithBlankLine(clean[rootInsertOff:]) {
			suffix = nl
		}
		edits = append(edits, tomlByteEdit{
			start: rootInsertOff,
			end:   rootInsertOff,
			order: nextOrder(),
			repl:  []byte(prefix + rootPayload + suffix),
		})
	}

	patchedClean, err := applyTOMLByteEdits(clean, edits)
	if err != nil {
		return nil, err
	}

	if len(appendedTables) > 0 {
		var appBuf bytes.Buffer
		if len(bytes.TrimSpace(patchedClean)) > 0 {
			if !bytes.HasSuffix(patchedClean, []byte("\n")) {
				appBuf.WriteString(nl)
			}
			if !endsWithBlankLine(patchedClean) {
				appBuf.WriteString(nl)
			}
		}
		for i, grp := range appendedTables {
			if i > 0 {
				appBuf.WriteString(nl)
			}
			appBuf.WriteString("[" + formatTOMLPathHeader(grp.tablePath) + "]" + nl)
			for _, l := range grp.lines {
				appBuf.WriteString(l + nl)
			}
		}
		patchedClean = append(patchedClean, appBuf.Bytes()...)
	}

	if len(bytes.TrimSpace(patchedClean)) > 0 && !bytes.HasSuffix(patchedClean, []byte("\n")) {
		patchedClean = append(patchedClean, []byte(nl)...)
	}

	outBytes := patchedClean
	if hadBOM && len(outBytes) > 0 {
		outBytes = append(append([]byte(nil), utf8BOM...), outBytes...)
	}

	// Fail-closed TOML 1.0 syntax & duplicate-table semantic gate (Quirk 6).
	if err := ValidateTOML(outBytes); err != nil {
		return nil, &ui.UserError{
			Title: fmt.Sprintf("合并后的 %s 未通过 TOML 语法校验，已取消写入", displayName),
			Cause: err.Error(),
			Fix:   []string{fmt.Sprintf("请检查现有 %s 是否包含非标准或冲突的 TOML 结构后重试。", displayName)},
			Err:   err,
		}
	}

	newDoc, err := ParseTOMLDoc(outBytes, displayName)
	if err != nil {
		return nil, err
	}

	res := &TOMLPatchResult{Data: outBytes}
	for _, tr := range tracked {
		dotPath := tr.op.dotPath()
		prev, hadPrev := prevByPath[dotPath]

		switch tr.op.Policy {
		case PolicyOverwrite:
			val, found, err := GetTOMLPathSegments(newDoc, tr.op.Path)
			if err != nil || !found {
				return nil, fmt.Errorf("校验写入后的 %s 失败", dotPath)
			}
			hash, err := CanonicalJSONSHA256(dotPath, val)
			if err != nil {
				return nil, err
			}
			preExisted := tr.preExisted
			secCreated := tr.sectionCreated
			if hadPrev {
				preExisted = prev.PreExisted
				secCreated = prev.SectionCreated
			}
			res.ManagedEntries = append(res.ManagedEntries, ManagedEntry{
				Path:           dotPath,
				Policy:         PolicyOverwrite,
				PreExisted:     preExisted,
				SectionCreated: secCreated,
				WrittenSHA256:  hash,
			})

		case PolicySetIfAbsent:
			if !tr.applied {
				if hadPrev && prev.Policy == PolicySetIfAbsent {
					if curVal, found, err := GetTOMLPathSegments(newDoc, tr.op.Path); err == nil && found {
						if curHash, err := CanonicalJSONSHA256(dotPath, curVal); err == nil && curHash == prev.WrittenSHA256 {
							res.ManagedEntries = append(res.ManagedEntries, prev)
						}
					}
				}
				continue
			}
			val, found, err := GetTOMLPathSegments(newDoc, tr.op.Path)
			if err != nil || !found {
				return nil, fmt.Errorf("校验写入后的 %s 失败", dotPath)
			}
			hash, err := CanonicalJSONSHA256(dotPath, val)
			if err != nil {
				return nil, err
			}
			entry := ManagedEntry{
				Path:           dotPath,
				Policy:         PolicySetIfAbsent,
				PreExisted:     false,
				SectionCreated: tr.sectionCreated,
				WrittenSHA256:  hash,
			}
			if hadPrev {
				entry.PreExisted = prev.PreExisted
				entry.SectionCreated = prev.SectionCreated || entry.SectionCreated
			}
			res.ManagedEntries = append(res.ManagedEntries, entry)
			res.AppliedDefaults = append(res.AppliedDefaults, tr.op.defaultKey())
		}
	}

	return res, nil
}

// PlanTOMLRestore executes Phase 1 (read-only validation & lossless surgical revert planning)
// for a single TOML file recorded in BackupManifest.
func PlanTOMLRestore(backupDir, home, backupKey string, rec FileBackupRecord, schemaVersion int, force bool) (*TOMLRestorePlan, error) {
	return PlanTOMLRestoreWithScope(backupDir, home, "", backupKey, rec, schemaVersion, force)
}

// PlanTOMLRestoreWithScope executes Phase 1 restore planning for a TOML file using explicit configHome and userHome scopes.
func PlanTOMLRestoreWithScope(backupDir, configHome, userHome, backupKey string, rec FileBackupRecord, schemaVersion int, force bool) (*TOMLRestorePlan, error) {
	targetPath, err := ResolveScopedTargetPath(configHome, userHome, backupKey, rec)
	if err != nil {
		return nil, err
	}
	plan := &TOMLRestorePlan{
		BackupKey:  backupKey,
		TargetPath: targetPath,
		Private:    rec.Private,
	}

	readBackup := func() ([]byte, error) {
		b, err := os.ReadFile(filepath.Join(backupDir, backupKey))
		if err != nil {
			return nil, fmt.Errorf("读取备份文件 %s 失败：%w", backupKey, err)
		}
		return b, nil
	}

	if force {
		if rec.OriginalExisted {
			data, err := readBackup()
			if err != nil {
				return nil, err
			}
			plan.Action = TOMLRestoreSnapshot
			plan.Data = data
		} else {
			plan.Action = TOMLRestoreDelete
		}
		return plan, nil
	}

	current, exists, err := ReadOptional(targetPath)
	if err != nil {
		return nil, fmt.Errorf("检查 %s 失败：%w", backupKey, err)
	}
	if !exists {
		if rec.OriginalExisted {
			data, err := readBackup()
			if err != nil {
				return nil, err
			}
			plan.Action = TOMLRestoreSnapshot
			plan.Data = data
		} else {
			plan.Action = TOMLRestoreNoop
		}
		return plan, nil
	}

	// Fast path: whole file untouched since our last managed write.
	if rec.ManagedSHA256 != "" && SHA256Hex(current) == rec.ManagedSHA256 {
		if rec.OriginalExisted {
			data, err := readBackup()
			if err != nil {
				return nil, err
			}
			plan.Action = TOMLRestoreSnapshot
			plan.Data = data
		} else {
			plan.Action = TOMLRestoreDelete
		}
		return plan, nil
	}

	// File drifted since last write.
	if len(rec.ManagedEntries) == 0 {
		if schemaVersion < ManifestSchemaV2 {
			return nil, legacyV1TamperError(backupKey)
		}
		plan.Action = TOMLRestoreNoop
		return plan, nil
	}

	curDoc, err := ParseTOMLDoc(current, backupKey)
	if err != nil {
		var ue *ui.UserError
		if errors.As(err, &ue) && strings.Contains(ue.Title, "UTF-16") {
			return nil, err
		}
		return nil, &ui.UserError{
			Title: fmt.Sprintf("检测到 %s 格式已损坏或被外部修改，已停止还原", backupKey),
			Cause: err.Error(),
			Fix: []string{
				"请先检查该文件内容是否需要保留。",
				"如确定要强制覆盖还原为备份快照，请附加 --force 参数重试。",
			},
			Err: err,
		}
	}

	type plannedRevertOp struct {
		entry  ManagedEntry
		segs   []string
		action string // "delete", "restore", "skip"
		isMap  bool
	}
	ops := make([]plannedRevertOp, 0, len(rec.ManagedEntries))
	needBackup := false

	for _, entry := range rec.ManagedEntries {
		segs := parseManagedDotPath(entry.Path)
		if len(segs) == 0 {
			return nil, fmt.Errorf("备份清单中存在无效路径 %q", entry.Path)
		}
		curVal, found, err := GetTOMLPathSegments(curDoc, segs)
		if err != nil {
			return nil, &ui.UserError{
				Title: fmt.Sprintf("检测到 %s 中的受管节点结构被修改，已停止还原", backupKey),
				Cause: err.Error(),
				Fix: []string{
					"如需保留手动修改，无需继续操作。",
					"如确定要强制覆盖还原，请附加 --force 参数重试。",
				},
				Err: err,
			}
		}

		var curHash string
		_, isMap := curVal.(map[string]any)
		if found {
			curHash, err = CanonicalJSONSHA256(entry.Path, curVal)
			if err != nil {
				return nil, err
			}
		}

		switch entry.Policy {
		case PolicyOverwrite:
			if !found || curHash != entry.WrittenSHA256 {
				return nil, &ui.UserError{
					Title: fmt.Sprintf("检测到 %s 已被手动修改，已停止还原", backupKey),
					Cause: fmt.Sprintf("受管配置项 %s 与 agent-onboard 写入时的校验值不一致，为避免覆盖你的手工改动已中止操作。", entry.Path),
					Fix: []string{
						"如需保留手动修改，无需继续操作。",
						"如确定要强制覆盖还原，请附加 --force 参数重试。",
					},
				}
			}
			if entry.PreExisted {
				needBackup = true
				ops = append(ops, plannedRevertOp{entry: entry, segs: segs, action: "restore", isMap: isMap})
			} else {
				ops = append(ops, plannedRevertOp{entry: entry, segs: segs, action: "delete", isMap: isMap})
			}

		case PolicySetIfAbsent:
			if !found {
				ops = append(ops, plannedRevertOp{entry: entry, segs: segs, action: "skip", isMap: isMap})
				continue
			}
			if curHash != entry.WrittenSHA256 {
				plan.SkippedEntries = append(plan.SkippedEntries, entry.Path)
				ops = append(ops, plannedRevertOp{entry: entry, segs: segs, action: "skip", isMap: isMap})
				continue
			}
			if entry.PreExisted {
				needBackup = true
				ops = append(ops, plannedRevertOp{entry: entry, segs: segs, action: "restore", isMap: isMap})
			} else {
				ops = append(ops, plannedRevertOp{entry: entry, segs: segs, action: "delete", isMap: isMap})
			}

		default:
			return nil, fmt.Errorf("未知的托管策略 %q（文件 %s，路径 %s）", entry.Policy, backupKey, entry.Path)
		}
	}

	curClean, hadBOM, nl := detectTOMLFormat(current)
	curSpans, err := scanTOMLSpans(curClean)
	if err != nil {
		return nil, surgicalFailClosedError(backupKey, "", err)
	}

	var origDoc map[string]any
	var origClean []byte
	var origSpans []tomlExprSpan
	if needBackup {
		origBytes, err := readBackup()
		if err != nil {
			return nil, err
		}
		origDoc, err = ParseTOMLDoc(origBytes, backupKey+"（备份）")
		if err != nil {
			return nil, &ui.UserError{
				Title: fmt.Sprintf("无法解析 %s 的备份快照，已停止精准还原", backupKey),
				Cause: err.Error(),
				Fix:   []string{"如确定要强制恢复原始备份文件，请附加 --force 参数重试。"},
				Err:   err,
			}
		}
		origClean, _, _ = detectTOMLFormat(origBytes)
		origSpans, err = scanTOMLSpans(origClean)
		if err != nil {
			return nil, surgicalFailClosedError(backupKey, "", err)
		}
	}

	var edits []tomlByteEdit
	editOrder := 0
	nextOrder := func() int {
		editOrder++
		return editOrder
	}
	deletedKVIndices := map[int]bool{}
	pruneCandidateTables := map[int]bool{}

	for _, op := range ops {
		if op.action == "skip" {
			continue
		}

		if op.isMap {
			tIdx := findExplicitTableSpan(curSpans, op.segs)
			if tIdx < 0 {
				return nil, surgicalFailClosedError(backupKey, op.entry.Path, errors.New("未找到标准表头，无法安全执行区块级撤回"))
			}
			spanStart := curSpans[tIdx].lineStart
			spanEnd := tableLastKVEnd(curSpans, tIdx)

			switch op.action {
			case "delete":
				edits = append(edits, tomlByteEdit{start: spanStart, end: spanEnd, order: nextOrder()})
			case "restore":
				if hasInlineOrDottedConflictForTable(origSpans, op.segs) {
					return nil, surgicalFailClosedError(backupKey, op.entry.Path, errors.New("原始配置使用了复杂内联表或点分键结构，无法安全回填"))
				}
				origTIdx := findExplicitTableSpan(origSpans, op.segs)
				if origTIdx >= 0 {
					origStart := origSpans[origTIdx].lineStart
					origEnd := tableLastKVEnd(origSpans, origTIdx)
					origSlice := normalizeLineEndings(origClean[origStart:origEnd], nl)
					edits = append(edits, tomlByteEdit{start: spanStart, end: spanEnd, order: nextOrder(), repl: origSlice})
				} else {
					// Original table only existed implicitly via sub-tables or [[array_tables]]
					// (or did not exist in backup): delete the explicit [table] block we added.
					edits = append(edits, tomlByteEdit{start: spanStart, end: spanEnd, order: nextOrder()})
				}
			}
			continue
		}

		// Scalar key revert.
		kvIdx := findScalarKeyValueSpan(curSpans, op.segs)
		if kvIdx < 0 {
			return nil, surgicalFailClosedError(backupKey, op.entry.Path, errors.New("未找到可安全撤回的独立键值行"))
		}
		kvSpan := curSpans[kvIdx]

		deleteKV := func() {
			deletedKVIndices[kvIdx] = true
			edits = append(edits, tomlByteEdit{start: kvSpan.lineStart, end: kvSpan.lineEnd, order: nextOrder()})
			if op.entry.SectionCreated && len(kvSpan.section) > 0 {
				if secIdx := findExplicitTableSpan(curSpans, kvSpan.section); secIdx >= 0 {
					pruneCandidateTables[secIdx] = true
				}
			}
		}

		switch op.action {
		case "delete":
			deleteKV()
		case "restore":
			origVal, origFound, err := GetTOMLPathSegments(origDoc, op.segs)
			if err != nil {
				return nil, surgicalFailClosedError(backupKey, op.entry.Path, err)
			}
			if !origFound {
				deleteKV()
				continue
			}
			origKVIdx := findScalarKeyValueSpan(origSpans, op.segs)
			if origKVIdx >= 0 && slices.Equal(origSpans[origKVIdx].section, kvSpan.section) {
				origSlice := normalizeLineEndings(origClean[origSpans[origKVIdx].lineStart:origSpans[origKVIdx].lineEnd], nl)
				edits = append(edits, tomlByteEdit{start: kvSpan.lineStart, end: kvSpan.lineEnd, order: nextOrder(), repl: origSlice})
			} else {
				formatted, err := formatTOMLScalar(origVal)
				if err != nil {
					return nil, surgicalFailClosedError(backupKey, op.entry.Path, err)
				}
				leaf := formatTOMLKeySegment(op.segs[len(op.segs)-1])
				edits = append(edits, tomlByteEdit{
					start: kvSpan.lineStart,
					end:   kvSpan.lineEnd,
					order: nextOrder(),
					repl:  []byte(fmt.Sprintf("%s = %s%s", leaf, formatted, nl)),
				})
			}
		}
	}

	// Prune created [table] headers whose direct KeyValues were ALL deleted during this revert,
	// while keeping any standalone user comments that sat below the header.
	for secIdx := range pruneCandidateTables {
		hasRemainingKV := false
		for k := secIdx + 1; k < len(curSpans); k++ {
			if curSpans[k].kind == unstable.Table || curSpans[k].kind == unstable.ArrayTable {
				break
			}
			if curSpans[k].kind == unstable.KeyValue && !deletedKVIndices[k] {
				hasRemainingKV = true
				break
			}
		}
		if !hasRemainingKV {
			edits = append(edits, tomlByteEdit{
				start: curSpans[secIdx].lineStart,
				end:   curSpans[secIdx].lineEnd,
				order: nextOrder(),
			})
		}
	}

	editedClean, err := applyTOMLByteEdits(curClean, edits)
	if err != nil {
		return nil, surgicalFailClosedError(backupKey, "", err)
	}
	editedClean = compactTOMLGaps(editedClean, nl)

	if !rec.OriginalExisted && len(bytes.TrimSpace(editedClean)) == 0 {
		plan.Action = TOMLRestoreDelete
		return plan, nil
	}

	outBytes := editedClean
	if hadBOM && len(outBytes) > 0 {
		outBytes = append(append([]byte(nil), utf8BOM...), outBytes...)
	}

	if err := ValidateTOML(outBytes); err != nil {
		return nil, &ui.UserError{
			Title: fmt.Sprintf("精准撤回 %s 后未能通过 TOML 语法校验，已停止还原", backupKey),
			Cause: err.Error(),
			Fix:   []string{"请先核对文件结构；如确定要强制覆盖还原为备份快照，请附加 --force 参数重试。"},
			Err:   err,
		}
	}

	editedDoc, err := ParseTOMLDoc(outBytes, backupKey)
	if err != nil {
		return nil, err
	}
	for _, op := range ops {
		val, found, err := GetTOMLPathSegments(editedDoc, op.segs)
		if err != nil {
			return nil, surgicalFailClosedError(backupKey, op.entry.Path, err)
		}
		switch op.action {
		case "delete":
			if found {
				return nil, surgicalFailClosedError(backupKey, op.entry.Path, errors.New("撤回后仍残留受管配置项"))
			}
		case "restore":
			origVal, origFound, err := GetTOMLPathSegments(origDoc, op.segs)
			if err != nil {
				return nil, surgicalFailClosedError(backupKey, op.entry.Path, err)
			}
			if origFound {
				if !found {
					return nil, surgicalFailClosedError(backupKey, op.entry.Path, errors.New("未能恢复原始配置项"))
				}
				gotH, err1 := CanonicalJSONSHA256(op.entry.Path, val)
				wantH, err2 := CanonicalJSONSHA256(op.entry.Path, origVal)
				if err1 != nil || err2 != nil || gotH != wantH {
					return nil, surgicalFailClosedError(backupKey, op.entry.Path, errors.New("恢复后的值与原始备份不一致"))
				}
			} else if found {
				return nil, surgicalFailClosedError(backupKey, op.entry.Path, errors.New("撤回后仍残留受管配置项"))
			}
		case "skip":
			if curVal, curFound, err := GetTOMLPathSegments(curDoc, op.segs); err == nil && curFound {
				if !found {
					return nil, surgicalFailClosedError(backupKey, op.entry.Path, errors.New("未能保留用户修改后的配置项"))
				}
				gotH, err1 := CanonicalJSONSHA256(op.entry.Path, val)
				wantH, err2 := CanonicalJSONSHA256(op.entry.Path, curVal)
				if err1 != nil || err2 != nil || gotH != wantH {
					return nil, surgicalFailClosedError(backupKey, op.entry.Path, errors.New("保留项与当前值不一致"))
				}
			}
		}
	}

	plan.Action = TOMLRestoreSurgical
	plan.Data = outBytes
	return plan, nil
}

// ExecuteTOMLRestorePlan executes Phase 2 for a single pre-checked TOMLRestorePlan.
func ExecuteTOMLRestorePlan(plan *TOMLRestorePlan) error {
	if plan == nil || plan.Action == TOMLRestoreNoop {
		return nil
	}
	switch plan.Action {
	case TOMLRestoreDelete:
		if err := os.Remove(plan.TargetPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("清理新建文件 %s 失败：%w", plan.BackupKey, err)
		}
		return nil
	case TOMLRestoreSnapshot, TOMLRestoreSurgical:
		if err := os.MkdirAll(filepath.Dir(plan.TargetPath), 0o700); err != nil {
			return fmt.Errorf("创建目标目录失败：%w", err)
		}
		if plan.Private {
			if _, _, err := WritePrivateFile(plan.TargetPath, plan.Data, 0o600); err != nil {
				return fmt.Errorf("还原 %s 失败：%w", plan.BackupKey, err)
			}
			return nil
		}
		if err := WriteFileAtomic(plan.TargetPath, plan.Data, 0o600); err != nil {
			return fmt.Errorf("还原 %s 失败：%w", plan.BackupKey, err)
		}
		return nil
	default:
		return fmt.Errorf("不支持的 TOML 恢复动作：%q", plan.Action)
	}
}

func applyTOMLByteEdits(data []byte, edits []tomlByteEdit) ([]byte, error) {
	if len(edits) == 0 {
		return append([]byte(nil), data...), nil
	}
	sorted := append([]tomlByteEdit(nil), edits...)
	sort.SliceStable(sorted, func(i, j int) bool {
		if sorted[i].start != sorted[j].start {
			return sorted[i].start < sorted[j].start
		}
		if sorted[i].end != sorted[j].end {
			return sorted[i].end < sorted[j].end
		}
		return sorted[i].order < sorted[j].order
	})

	var buf bytes.Buffer
	cursor := 0
	for _, ed := range sorted {
		if ed.start < cursor || ed.end < ed.start || ed.end > len(data) {
			return nil, fmt.Errorf("内部错误：TOML 字节补丁区间重叠或越界 (%d..%d, cursor=%d, len=%d)", ed.start, ed.end, cursor, len(data))
		}
		buf.Write(data[cursor:ed.start])
		buf.Write(ed.repl)
		cursor = ed.end
	}
	buf.Write(data[cursor:])
	return buf.Bytes(), nil
}

// compactTOMLGaps collapses leading, trailing, and consecutive blank lines strictly in gaps
// outside KeyValue AST spans so multiline strings ("""...""" / ”'...”') and multiline arrays
// are never modified byte-for-byte.
func compactTOMLGaps(data []byte, nl string) []byte {
	if len(bytes.TrimSpace(data)) == 0 {
		return nil
	}
	spans, err := scanTOMLSpans(data)
	if err != nil {
		return data
	}

	type segment struct {
		isKV bool
		raw  []byte
	}
	var segs []segment
	cursor := 0
	for _, s := range spans {
		if s.kind != unstable.KeyValue {
			continue
		}
		if s.lineStart > cursor {
			segs = append(segs, segment{isKV: false, raw: data[cursor:s.lineStart]})
		}
		segs = append(segs, segment{isKV: true, raw: data[s.lineStart:s.lineEnd]})
		cursor = s.lineEnd
	}
	if cursor < len(data) {
		segs = append(segs, segment{isKV: false, raw: data[cursor:]})
	}

	var out bytes.Buffer
	started := false
	pendingBlank := false

	for _, seg := range segs {
		if seg.isKV {
			if started && pendingBlank {
				out.WriteString(nl)
				pendingBlank = false
			}
			out.Write(seg.raw)
			if len(seg.raw) > 0 && seg.raw[len(seg.raw)-1] != '\n' {
				out.WriteString(nl)
			}
			started = true
			continue
		}

		gap := strings.ReplaceAll(string(seg.raw), "\r\n", "\n")
		lines := strings.Split(gap, "\n")
		if len(lines) > 0 && lines[len(lines)-1] == "" {
			lines = lines[:len(lines)-1]
		}
		for _, line := range lines {
			if strings.TrimSpace(line) == "" {
				if started {
					pendingBlank = true
				}
				continue
			}
			if started && pendingBlank {
				out.WriteString(nl)
				pendingBlank = false
			}
			out.WriteString(line)
			out.WriteString(nl)
			started = true
		}
	}

	if !started {
		return nil
	}
	return out.Bytes()
}

func normalizeLineEndings(b []byte, nl string) []byte {
	lf := bytes.ReplaceAll(b, []byte("\r\n"), []byte("\n"))
	if nl == "\r\n" {
		return bytes.ReplaceAll(lf, []byte("\n"), []byte("\r\n"))
	}
	return lf
}

func endsWithBlankLine(b []byte) bool {
	return bytes.HasSuffix(b, []byte("\r\n\r\n")) || bytes.HasSuffix(b, []byte("\n\n"))
}

func startsWithBlankLine(b []byte) bool {
	i := 0
	for i < len(b) && (b[i] == ' ' || b[i] == '\t') {
		i++
	}
	if i < len(b) && b[i] == '\r' {
		i++
	}
	return i < len(b) && b[i] == '\n'
}

func renderTOMLSectionBlock(path []string, kvs []TOMLKV, nl string) (string, error) {
	var b strings.Builder
	b.WriteString("[")
	b.WriteString(formatTOMLPathHeader(path))
	b.WriteString("]")
	b.WriteString(nl)
	for _, kv := range kvs {
		valStr, err := formatTOMLScalar(kv.Value)
		if err != nil {
			return "", fmt.Errorf("格式化 [%s] 键 %s 失败：%w", formatTOMLPathHeader(path), kv.Key, err)
		}
		b.WriteString(formatTOMLKeySegment(kv.Key))
		b.WriteString(" = ")
		b.WriteString(valStr)
		b.WriteString(nl)
	}
	return b.String(), nil
}

func formatTOMLPathHeader(path []string) string {
	parts := make([]string, len(path))
	for i, seg := range path {
		parts[i] = formatTOMLKeySegment(seg)
	}
	return strings.Join(parts, ".")
}

func formatTOMLKeySegment(seg string) string {
	if isTOMLBareKey(seg) {
		return seg
	}
	return formatTOMLString(seg)
}

func isTOMLBareKey(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		isAlpha := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
		isDigit := c >= '0' && c <= '9'
		if !isAlpha && !isDigit && c != '_' && c != '-' {
			return false
		}
	}
	return true
}

// formatTOMLString formats s as a TOML 1.0 basic string, escaping control bytes 0x00..0x1F AND 0x7F (DEL).
func formatTOMLString(s string) string {
	var b strings.Builder
	b.Grow(len(s) + 2)
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '\\':
			b.WriteString(`\\`)
		case '"':
			b.WriteString(`\"`)
		case '\b':
			b.WriteString(`\b`)
		case '\t':
			b.WriteString(`\t`)
		case '\n':
			b.WriteString(`\n`)
		case '\f':
			b.WriteString(`\f`)
		case '\r':
			b.WriteString(`\r`)
		default:
			if r < 0x20 || r == 0x7F {
				fmt.Fprintf(&b, `\u%04x`, r)
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
	return b.String()
}

func formatTOMLScalar(v any) (string, error) {
	switch val := v.(type) {
	case string:
		return formatTOMLString(val), nil
	case bool:
		if val {
			return "true", nil
		}
		return "false", nil
	case int:
		return strconv.Itoa(val), nil
	case int64:
		return strconv.FormatInt(val, 10), nil
	case uint64:
		return strconv.FormatUint(val, 10), nil
	case float64:
		return strconv.FormatFloat(val, 'f', -1, 64), nil
	case json.Number:
		return val.String(), nil
	default:
		return "", fmt.Errorf("不支持的 TOML 标量类型 %T", v)
	}
}

func legacyV1TamperError(backupKey string) error {
	return &ui.UserError{
		Title: fmt.Sprintf("检测到 %s 已被修改（旧版 v1 备份清单），已停止还原", backupKey),
		Cause: "当前文件内容与 agent-onboard 写入时的校验值不一致（可能是你手动修改过，或客户端首次启动自动追加了配置）。旧版 v1 清单不支持字段级精准撤回，为避免覆盖你的改动已中止操作。",
		Fix: []string{
			"如需保留当前改动，无需继续操作。",
			"核对文件确认无需保留新增内容后，可附加 --force 参数强制覆盖还原。",
			"或重新运行 agent-onboard configure 自动升级为新版字段级清单后再执行还原。",
		},
	}
}

func surgicalFailClosedError(backupKey, path string, err error) error {
	cause := fmt.Sprintf("校验异常：%v", err)
	if path != "" {
		cause = fmt.Sprintf("受管配置项 %s 存在复杂结构或校验异常：%v", path, err)
	}
	return &ui.UserError{
		Title: fmt.Sprintf("无法安全执行 %s 的字段级精准撤回，已停止还原", backupKey),
		Cause: cause,
		Fix: []string{
			"请先检查该文件内容是否需要保留。",
			"如确定要强制覆盖还原为原始备份，请附加 --force 参数重试。",
		},
		Err: err,
	}
}
