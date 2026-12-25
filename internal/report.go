package internal

import (
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
)

// ReportData is the structured JSON payload embedded into the Vue 3 HTML report.
type ReportData struct {
	Meta           ReportMeta         `json:"meta"`
	CheckedTables  []CheckedTableItem `json:"checked_tables"`
	Tables         []ReportTableDiff  `json:"tables"`
	ExtraDestItems []ExtraDestItem    `json:"extra_dest_items"`
}

// ReportMeta contains run-level metadata for the report header and KPI cards.
type ReportMeta struct {
	Version            string `json:"version"`
	Source             string `json:"source"`
	Dest               string `json:"dest"`
	SourceDB           string `json:"source_db"`
	DestDB             string `json:"dest_db"`
	ConfigPath         string `json:"config_path"`
	ReportPath         string `json:"report_path"`
	HostName           string `json:"host_name"`
	StartTime          string `json:"start_time"`
	EndTime            string `json:"end_time"`
	Duration           string `json:"duration"`
	Sync               bool   `json:"sync"`
	Drop               bool   `json:"drop"`
	FieldOrder         bool   `json:"field_order"`
	SingleSchemaChange bool   `json:"single_schema_change"`
	CheckedCount       int    `json:"checked_count"`
	ChangedCount       int    `json:"changed_count"`
	ChangedTableCount  int    `json:"changed_table_count"`
	UnchangedCount     int    `json:"unchanged_count"`
	ExtraDestCount     int    `json:"extra_dest_count"`
	FailedCount        int    `json:"failed_count"`
	CreateCount        int    `json:"create_count"`
	AlterCount         int    `json:"alter_count"`
	DropCount          int    `json:"drop_count"`
}

// CheckedTableItem records every inspected table so even zero-diff reports show full coverage.
type CheckedTableItem struct {
	Name   string `json:"name"`
	Status string `json:"status"` // changed, unchanged, dest_only
}

// ReportTableDiff represents one changed table (or single-change statement) item in the report.
type ReportTableDiff struct {
	Index          int       `json:"index"`
	Name           string    `json:"name"`
	AlterType      string    `json:"alter_type"` // create, alter, drop
	Comment        string    `json:"comment"`
	RelationTables []string  `json:"relation_tables"`
	SyncStatus     string    `json:"sync_status"` // preview, success, failed
	SyncError      string    `json:"sync_error"`
	Duration       string    `json:"duration"`
	SQLs           []string  `json:"sqls"`
	RawSQLBlock    string    `json:"raw_sql_block"`
	SourceSchema   string    `json:"source_schema"`
	DestSchema     string    `json:"dest_schema"`
	SchemaAfter    string    `json:"schema_after"`
	DiffRows       []DiffRow `json:"diff_rows"`
	Tags           []RiskTag `json:"tags"`
	CommentOnly    bool      `json:"comment_only"`
	HasWarning     bool      `json:"has_warning"`
	HasDanger      bool      `json:"has_danger"`
}

// RiskTag classifies change types and operational risks for quick review.
type RiskTag struct {
	Level  string `json:"level"` // info, warn, danger, success
	Label  string `json:"label"`
	Detail string `json:"detail"`
}

// ExtraDestItem represents an object that only exists in the destination database (read-only reference when -drop is off).
type ExtraDestItem struct {
	Table      string `json:"table"`
	Kind       string `json:"kind"` // table, column, index, foreign_key
	Name       string `json:"name"`
	Definition string `json:"definition"`
	DropSQL    string `json:"drop_sql"`
}

// DiffSegment is one inline highlighted chunk inside a modified line.
type DiffSegment struct {
	Text    string `json:"text"`
	Changed bool   `json:"changed"`
}

// DiffRow is one aligned row in side-by-side / unified schema diff view.
// Dest is treated as "before" (left) and Source as "after" (right).
type DiffRow struct {
	Type       string        `json:"type"` // equal, add, del, modify
	DestLine   int           `json:"dest_line"`
	SourceLine int           `json:"source_line"`
	DestText   string        `json:"dest_text"`
	SourceText string        `json:"source_text"`
	DestSegs   []DiffSegment `json:"dest_segs,omitempty"`
	SourceSegs []DiffSegment `json:"source_segs,omitempty"`
}

// collectExtraDestItems inspects destination-only columns, indexes, and foreign keys when -drop is disabled.
func collectExtraDestItems(table string, diff *SchemaDiff, cfg *Config) []ExtraDestItem {
	if diff == nil || diff.Source == nil || diff.Dest == nil {
		return nil
	}
	if cfg != nil && cfg.Drop {
		return nil
	}
	var items []ExtraDestItem

	// Destination-only columns
	for _, colName := range diff.Dest.Fields.Keys() {
		if cfg != nil && cfg.IsIgnoreField(table, colName) {
			continue
		}
		if _, has := diff.Source.Fields.Get(colName); !has {
			def, _ := diff.Dest.Fields.Get(colName)
			items = append(items, ExtraDestItem{
				Table:      table,
				Kind:       "column",
				Name:       colName,
				Definition: def,
				DropSQL:    fmt.Sprintf("ALTER TABLE `%s` DROP COLUMN `%s`;", table, colName),
			})
		}
	}

	// Destination-only indexes (sorted by name for stable output)
	idxNames := make([]string, 0, len(diff.Dest.IndexAll))
	for name := range diff.Dest.IndexAll {
		idxNames = append(idxNames, name)
	}
	sort.Strings(idxNames)
	for _, idxName := range idxNames {
		if cfg != nil && cfg.IsIgnoreIndex(table, idxName) {
			continue
		}
		if _, has := diff.Source.IndexAll[idxName]; !has {
			dIdx := diff.Dest.IndexAll[idxName]
			items = append(items, ExtraDestItem{
				Table:      table,
				Kind:       "index",
				Name:       idxName,
				Definition: dIdx.SQL,
				DropSQL:    fmt.Sprintf("ALTER TABLE `%s` %s;", table, dIdx.alterDropSQL()),
			})
		}
	}

	// Destination-only foreign keys
	fkNames := make([]string, 0, len(diff.Dest.ForeignAll))
	for name := range diff.Dest.ForeignAll {
		fkNames = append(fkNames, name)
	}
	sort.Strings(fkNames)
	for _, fkName := range fkNames {
		if cfg != nil && cfg.IsIgnoreForeignKey(table, fkName) {
			continue
		}
		if _, has := diff.Source.ForeignAll[fkName]; !has {
			dFk := diff.Dest.ForeignAll[fkName]
			items = append(items, ExtraDestItem{
				Table:      table,
				Kind:       "foreign_key",
				Name:       fkName,
				Definition: dFk.SQL,
				DropSQL:    fmt.Sprintf("ALTER TABLE `%s` %s;", table, dFk.alterDropSQL()),
			})
		}
	}

	return items
}

var indexColsReg = regexp.MustCompile(`\(([^()]+)\)`)
var dropClauseLineReg = regexp.MustCompile(`(?i)^\s*DROP\s+(TABLE|COLUMN|INDEX|KEY|PRIMARY\s+KEY|FOREIGN\s+KEY|CHECK|` + "`" + `)`)

// hasDropDDLClause checks whether any DDL operation line begins with a DROP clause,
// avoiding false positives when column comments contain the word "drop".
func hasDropDDLClause(sqls []string) bool {
	for _, stmt := range sqls {
		for _, line := range strings.Split(stmt, "\n") {
			if dropClauseLineReg.MatchString(line) {
				return true
			}
		}
	}
	return false
}

// extractIndexColSignature extracts normalized column list from an index SQL definition, e.g. "( `a`, `b` )" -> "`a`,`b`".
func extractIndexColSignature(indexSQL string) string {
	m := indexColsReg.FindStringSubmatch(indexSQL)
	if len(m) < 2 {
		return ""
	}
	parts := strings.Split(m[1], ",")
	for i, p := range parts {
		parts[i] = strings.ToLower(strings.TrimSpace(p))
	}
	return strings.Join(parts, ",")
}

// analyzeTableRiskTags inspects a table's alter data and emits structured risk/category tags.
func analyzeTableRiskTags(alter *TableAlterData, cfg *Config) (tags []RiskTag, commentOnly bool) {
	if alter == nil {
		return nil, false
	}

	switch alter.Type {
	case alterTypeCreate:
		return []RiskTag{{
			Level:  "success",
			Label:  "新建表",
			Detail: "目标库不存在该表，将执行 CREATE TABLE",
		}}, false
	case alterTypeDropTable:
		return []RiskTag{{
			Level:  "danger",
			Label:  "删除表",
			Detail: "高危操作：将删除目标库表及数据",
		}}, false
	}

	sqlAll := strings.Join(alter.SQL, "\n")
	singleMode := cfg != nil && cfg.SingleSchemaChange

	addTag := func(level, label, detail string) {
		for i := range tags {
			if tags[i].Label == label {
				if detail != "" && !strings.Contains(tags[i].Detail, detail) {
					tags[i].Detail += "；" + detail
				}
				return
			}
		}
		tags = append(tags, RiskTag{Level: level, Label: label, Detail: detail})
	}

	hasDrop := hasDropDDLClause(alter.SQL)
	if hasDrop {
		addTag("danger", "含 DROP 操作", "包含删除字段/索引/约束语句，上线前请确认无业务依赖")
	}

	if alter.SchemaDiff == nil || alter.SchemaDiff.Source == nil || alter.SchemaDiff.Dest == nil {
		return tags, false
	}

	src := alter.SchemaDiff.Source
	dst := alter.SchemaDiff.Dest
	table := alter.Table

	var hasNonCommentChange bool
	var hasCommentChange bool

	// In SingleSchemaChange mode, restrict analysis to objects actually referenced by this single statement.
	stmtTargets := func(ident string) bool {
		if !singleMode {
			return true
		}
		return strings.Contains(sqlAll, "`"+ident+"`") || (ident == "PRIMARY KEY" && strings.Contains(strings.ToUpper(sqlAll), "PRIMARY KEY"))
	}

	// Analyze column changes
	for colName, srcDef := range src.Fields.Iter() {
		if cfg != nil && cfg.IsIgnoreField(table, colName) {
			continue
		}
		if !stmtTargets(colName) {
			continue
		}
		dstDef, existsInDest := dst.Fields.Get(colName)
		if !existsInDest {
			hasNonCommentChange = true
			addTag("info", "新增列", colName)
			continue
		}
		if srcDef == dstDef {
			continue
		}

		sInfo := src.FieldInfos[colName]
		dInfo := dst.FieldInfos[colName]
		if sInfo != nil && dInfo != nil {
			if sInfo.Equals(dInfo) {
				if strings.Contains(sqlAll, fmt.Sprintf("`%s`", colName)) {
					hasNonCommentChange = true
					addTag("info", "列顺序调整", colName)
				}
				continue
			}

			colHasNonComment := false
			if normalizeIntegerType(sInfo.ColumnType) != normalizeIntegerType(dInfo.ColumnType) {
				colHasNonComment = true
				addTag("warn", "列类型/长度变化", fmt.Sprintf("%s: %s → %s", colName, dInfo.ColumnType, sInfo.ColumnType))
			}
			if strings.ToUpper(dInfo.IsNullAble) == "YES" && strings.ToUpper(sInfo.IsNullAble) == "NO" {
				colHasNonComment = true
				addTag("warn", "NULL → NOT NULL", fmt.Sprintf("%s（可能触发锁表重建，请确认存量无 NULL）", colName))
			} else if strings.ToUpper(dInfo.IsNullAble) != strings.ToUpper(sInfo.IsNullAble) {
				colHasNonComment = true
				addTag("info", "可空性变化", fmt.Sprintf("%s: %s → %s", colName, dInfo.IsNullAble, sInfo.IsNullAble))
			}

			// Default value changes
			if dInfo.ColumnDefault != nil && sInfo.ColumnDefault == nil {
				colHasNonComment = true
				addTag("warn", "移除默认值", fmt.Sprintf("%s 原默认值 %q 被移除", colName, *dInfo.ColumnDefault))
			} else if (dInfo.ColumnDefault == nil) != (sInfo.ColumnDefault == nil) ||
				(dInfo.ColumnDefault != nil && sInfo.ColumnDefault != nil && *dInfo.ColumnDefault != *sInfo.ColumnDefault) {
				colHasNonComment = true
				oldDef := "<NULL>"
				if dInfo.ColumnDefault != nil {
					oldDef = fmt.Sprintf("'%s'", *dInfo.ColumnDefault)
				}
				newDef := "<NULL>"
				if sInfo.ColumnDefault != nil {
					newDef = fmt.Sprintf("'%s'", *sInfo.ColumnDefault)
				}
				addTag("info", "默认值变化", fmt.Sprintf("%s: %s → %s", colName, oldDef, newDef))
			}

			if !sInfo.charsetEquals(dInfo) || !sInfo.collationEquals(dInfo) {
				colHasNonComment = true
				addTag("warn", "字符集/排序规则变化", colName)
			}
			if sInfo.Extra != dInfo.Extra {
				colHasNonComment = true
				addTag("info", "列属性变化", fmt.Sprintf("%s: %s → %s", colName, dInfo.Extra, sInfo.Extra))
			}
			if sInfo.ColumnComment != dInfo.ColumnComment {
				hasCommentChange = true
				if !colHasNonComment {
					addTag("info", "仅注释变化", colName)
				}
			}
			if colHasNonComment {
				hasNonCommentChange = true
			}
		} else {
			if isOnlyCommentDiff(dstDef, srcDef) {
				hasCommentChange = true
				addTag("info", "仅注释变化", colName)
			} else {
				hasNonCommentChange = true
				upperDst := strings.ToUpper(dstDef)
				upperSrc := strings.ToUpper(srcDef)
				if !strings.Contains(upperDst, "NOT NULL") && strings.Contains(upperSrc, "NOT NULL") {
					addTag("warn", "NULL → NOT NULL", colName)
				}
				if strings.Contains(upperDst, "DEFAULT ") && !strings.Contains(upperSrc, "DEFAULT ") {
					addTag("warn", "移除默认值", colName)
				}
			}
		}
	}

	// Build destination index column signature map in sorted key order for deterministic output.
	destIdxNames := make([]string, 0, len(dst.IndexAll))
	for dName := range dst.IndexAll {
		destIdxNames = append(destIdxNames, dName)
	}
	sort.Strings(destIdxNames)

	destSigToName := make(map[string]string, len(destIdxNames))
	for _, dName := range destIdxNames {
		if sig := extractIndexColSignature(dst.IndexAll[dName].SQL); sig != "" {
			if _, exists := destSigToName[sig]; !exists {
				destSigToName[sig] = dName
			}
		}
	}

	// Analyze index changes (sorted for deterministic output)
	srcIdxNames := make([]string, 0, len(src.IndexAll))
	for idxName := range src.IndexAll {
		srcIdxNames = append(srcIdxNames, idxName)
	}
	sort.Strings(srcIdxNames)

	for _, idxName := range srcIdxNames {
		if cfg != nil && cfg.IsIgnoreIndex(table, idxName) {
			continue
		}
		if !stmtTargets(idxName) {
			continue
		}
		sIdx := src.IndexAll[idxName]
		dIdx, existsInDest := dst.IndexAll[idxName]
		if !existsInDest {
			hasNonCommentChange = true
			sig := extractIndexColSignature(sIdx.SQL)
			if existingName, dup := destSigToName[sig]; dup && existingName != idxName {
				addTag("warn", "疑似重复索引", fmt.Sprintf("新增 `%s` 与目标库已有 `%s` 列定义相同 (%s)", idxName, existingName, sig))
			} else {
				addTag("info", "新增索引", idxName)
			}
		} else if sIdx.SQL != dIdx.SQL {
			hasNonCommentChange = true
			addTag("warn", "索引变更", idxName)
		}
	}

	// Analyze foreign key changes (sorted for deterministic output)
	srcFkNames := make([]string, 0, len(src.ForeignAll))
	for fkName := range src.ForeignAll {
		srcFkNames = append(srcFkNames, fkName)
	}
	sort.Strings(srcFkNames)

	for _, fkName := range srcFkNames {
		if cfg != nil && cfg.IsIgnoreForeignKey(table, fkName) {
			continue
		}
		if !stmtTargets(fkName) {
			continue
		}
		sFk := src.ForeignAll[fkName]
		dFk, existsInDest := dst.ForeignAll[fkName]
		if !existsInDest || sFk.SQL != dFk.SQL {
			hasNonCommentChange = true
			addTag("warn", "外键变更", fkName)
		}
	}

	commentOnly = hasCommentChange && !hasNonCommentChange && !hasDrop
	return tags, commentOnly
}

var commentClauseReg = regexp.MustCompile(`(?i)\s+COMMENT\s+'(?:''|[^'])*'`)

func isOnlyCommentDiff(a, b string) bool {
	sa := strings.TrimSpace(commentClauseReg.ReplaceAllString(a, ""))
	sb := strings.TrimSpace(commentClauseReg.ReplaceAllString(b, ""))
	return sa == sb && a != b
}

// maxLCSCells bounds the O(N*M) LCS DP table to ~2MB for extreme wide tables.
const maxLCSCells = 250000

// computeSchemaDiff produces side-by-side aligned rows (Dest=left/before, Source=right/after)
// using line-level LCS and inline prefix/suffix highlighting for modified lines.
func computeSchemaDiff(destRaw, sourceRaw string) []DiffRow {
	destLines := splitNonEmptySchema(destRaw)
	srcLines := splitNonEmptySchema(sourceRaw)

	n := len(destLines)
	m := len(srcLines)

	// Fast path when one side is empty (CREATE TABLE or DROP TABLE)
	if n == 0 {
		rows := make([]DiffRow, 0, m)
		for j, line := range srcLines {
			rows = append(rows, DiffRow{
				Type:       "add",
				SourceLine: j + 1,
				SourceText: line,
			})
		}
		return rows
	}
	if m == 0 {
		rows := make([]DiffRow, 0, n)
		for i, line := range destLines {
			rows = append(rows, DiffRow{
				Type:     "del",
				DestLine: i + 1,
				DestText: line,
			})
		}
		return rows
	}

	// Fallback to linear index-aligned diff when DDL line count is extraordinarily large.
	if n*m > maxLCSCells {
		return computeLinearFallbackDiff(destLines, srcLines)
	}

	// Standard LCS DP table
	dp := make([][]int, n+1)
	for i := range dp {
		dp[i] = make([]int, m+1)
	}
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			if destLines[i] == srcLines[j] {
				dp[i][j] = dp[i+1][j+1] + 1
			} else if dp[i+1][j] >= dp[i][j+1] {
				dp[i][j] = dp[i+1][j]
			} else {
				dp[i][j] = dp[i][j+1]
			}
		}
	}

	type rawOp struct {
		kind       string // equal, del, add
		destLine   int
		sourceLine int
		destText   string
		sourceText string
	}
	var ops []rawOp
	i, j := 0, 0
	for i < n && j < m {
		if destLines[i] == srcLines[j] {
			ops = append(ops, rawOp{kind: "equal", destLine: i + 1, sourceLine: j + 1, destText: destLines[i], sourceText: srcLines[j]})
			i++
			j++
		} else if dp[i+1][j] >= dp[i][j+1] {
			ops = append(ops, rawOp{kind: "del", destLine: i + 1, destText: destLines[i]})
			i++
		} else {
			ops = append(ops, rawOp{kind: "add", sourceLine: j + 1, sourceText: srcLines[j]})
			j++
		}
	}
	for i < n {
		ops = append(ops, rawOp{kind: "del", destLine: i + 1, destText: destLines[i]})
		i++
	}
	for j < m {
		ops = append(ops, rawOp{kind: "add", sourceLine: j + 1, sourceText: srcLines[j]})
		j++
	}

	// Merge contiguous del+add hunks into paired modify rows
	var rows []DiffRow
	idx := 0
	for idx < len(ops) {
		if ops[idx].kind == "equal" {
			rows = append(rows, DiffRow{
				Type:       "equal",
				DestLine:   ops[idx].destLine,
				SourceLine: ops[idx].sourceLine,
				DestText:   ops[idx].destText,
				SourceText: ops[idx].sourceText,
			})
			idx++
			continue
		}

		var dels []rawOp
		var adds []rawOp
		for idx < len(ops) && ops[idx].kind != "equal" {
			if ops[idx].kind == "del" {
				dels = append(dels, ops[idx])
			} else {
				adds = append(adds, ops[idx])
			}
			idx++
		}

		pairLen := len(dels)
		if len(adds) < pairLen {
			pairLen = len(adds)
		}
		for k := 0; k < pairLen; k++ {
			dSegs, sSegs := computeInlineDiff(dels[k].destText, adds[k].sourceText)
			rows = append(rows, DiffRow{
				Type:       "modify",
				DestLine:   dels[k].destLine,
				SourceLine: adds[k].sourceLine,
				DestText:   dels[k].destText,
				SourceText: adds[k].sourceText,
				DestSegs:   dSegs,
				SourceSegs: sSegs,
			})
		}
		for k := pairLen; k < len(dels); k++ {
			rows = append(rows, DiffRow{
				Type:     "del",
				DestLine: dels[k].destLine,
				DestText: dels[k].destText,
			})
		}
		for k := pairLen; k < len(adds); k++ {
			rows = append(rows, DiffRow{
				Type:       "add",
				SourceLine: adds[k].sourceLine,
				SourceText: adds[k].sourceText,
			})
		}
	}

	return rows
}

func computeLinearFallbackDiff(destLines, srcLines []string) []DiffRow {
	maxLen := len(destLines)
	if len(srcLines) > maxLen {
		maxLen = len(srcLines)
	}
	rows := make([]DiffRow, 0, maxLen)
	for i := 0; i < maxLen; i++ {
		hasD := i < len(destLines)
		hasS := i < len(srcLines)
		switch {
		case hasD && hasS && destLines[i] == srcLines[i]:
			rows = append(rows, DiffRow{Type: "equal", DestLine: i + 1, SourceLine: i + 1, DestText: destLines[i], SourceText: srcLines[i]})
		case hasD && hasS:
			dSegs, sSegs := computeInlineDiff(destLines[i], srcLines[i])
			rows = append(rows, DiffRow{Type: "modify", DestLine: i + 1, SourceLine: i + 1, DestText: destLines[i], SourceText: srcLines[i], DestSegs: dSegs, SourceSegs: sSegs})
		case hasD:
			rows = append(rows, DiffRow{Type: "del", DestLine: i + 1, DestText: destLines[i]})
		case hasS:
			rows = append(rows, DiffRow{Type: "add", SourceLine: i + 1, SourceText: srcLines[i]})
		}
	}
	return rows
}

func splitNonEmptySchema(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	raw = strings.ReplaceAll(raw, "\r\n", "\n")
	return strings.Split(raw, "\n")
}

// computeInlineDiff highlights the differing middle span between two modified lines using rune-level common prefix/suffix.
func computeInlineDiff(oldStr, newStr string) ([]DiffSegment, []DiffSegment) {
	oldRunes := []rune(oldStr)
	newRunes := []rune(newStr)

	prefix := 0
	minLen := len(oldRunes)
	if len(newRunes) < minLen {
		minLen = len(newRunes)
	}
	for prefix < minLen && oldRunes[prefix] == newRunes[prefix] {
		prefix++
	}

	suffix := 0
	for suffix < (len(oldRunes)-prefix) && suffix < (len(newRunes)-prefix) &&
		oldRunes[len(oldRunes)-1-suffix] == newRunes[len(newRunes)-1-suffix] {
		suffix++
	}

	buildSegs := func(rs []rune) []DiffSegment {
		var segs []DiffSegment
		if prefix > 0 {
			segs = append(segs, DiffSegment{Text: string(rs[:prefix]), Changed: false})
		}
		midEnd := len(rs) - suffix
		if midEnd > prefix {
			segs = append(segs, DiffSegment{Text: string(rs[prefix:midEnd]), Changed: true})
		}
		if suffix > 0 {
			segs = append(segs, DiffSegment{Text: string(rs[midEnd:]), Changed: false})
		}
		return segs
	}

	return buildSegs(oldRunes), buildSegs(newRunes)
}

var unsafeFilenameReg = regexp.MustCompile(`[^a-zA-Z0-9._-]+`)

// resolveHTMLReportPath determines where the HTML report should be saved.
// Uses explicit -html when set; otherwise derives a readable name from config filename or dest DB to prevent overwriting across runs.
func resolveHTMLReportPath(cfg *Config) string {
	if len(strings.TrimSpace(htmlResultPath)) > 0 {
		return strings.TrimSpace(htmlResultPath)
	}
	return defaultReportPath(cfg, ".html")
}

// resolveMarkdownReportPath returns the target path for -md export ("auto" derives a temp path, "-" prints to stdout).
func resolveMarkdownReportPath(cfg *Config) string {
	p := strings.TrimSpace(mdResultPath)
	if p == "" {
		return ""
	}
	if strings.EqualFold(p, "auto") {
		return defaultReportPath(cfg, ".md")
	}
	return p
}

func defaultReportPath(cfg *Config, ext string) string {
	name := "last"
	if cfg != nil {
		if cfg.ConfigPath != "" {
			base := filepath.Base(cfg.ConfigPath)
			base = strings.TrimSuffix(base, filepath.Ext(base))
			base = unsafeFilenameReg.ReplaceAllString(base, "_")
			if base != "" {
				name = base
			}
		} else if db := dsnDBName(cfg.DestDSN); db != "" {
			name = unsafeFilenameReg.ReplaceAllString(db, "_")
		}
	}
	return filepath.Join(os.TempDir(), fmt.Sprintf("mysql-schema-sync_%s%s", name, ext))
}

// openReportFile opens the generated HTML report using the system browser / opener command.
func openReportFile(fp string) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", fp)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", fp)
	default:
		if openBin, err := exec.LookPath("open"); err == nil {
			cmd = exec.Command(openBin, fp)
		} else if xdgBin, err := exec.LookPath("xdg-open"); err == nil {
			cmd = exec.Command(xdgBin, fp)
		} else {
			log.Println("open report skipped: neither 'open' nor 'xdg-open' found in PATH")
			return
		}
	}
	if err := cmd.Start(); err != nil {
		log.Println("open report failed:", fp, err)
		return
	}
	// Reap child process asynchronously to avoid <defunct> zombies when combined with -http.
	go func() {
		_ = cmd.Wait()
	}()
	log.Println("opened html report:", fp)
}
