package internal

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"html"
	"strings"
)

//go:embed assets/vue.global.prod.js
var vue3RuntimeJS string

//go:embed assets/report.html
var reportHTMLTemplate string

// renderReportHTML renders the self-contained offline Vue 3 HTML report from ReportData.
func renderReportHTML(data *ReportData, title string) (string, error) {
	bs, err := json.Marshal(data)
	if err != nil {
		return "", err
	}
	// Escape sequences that could prematurely close <script> or enter HTML5 script escaped state.
	safeJSON := strings.NewReplacer(
		"</", `<\/`,
		"<!--", `\u003c!--`,
		"-->", `--\u003e`,
		"\u2028", `\u2028`,
		"\u2029", `\u2029`,
	).Replace(string(bs))

	// Single-pass replacement prevents secondary placeholder injection when DDL/comments contain placeholder tokens.
	replacer := strings.NewReplacer(
		"__REPORT_TITLE__", html.EscapeString(title),
		"__REPORT_DATA_JSON__", safeJSON,
		"/*__VUE3_RUNTIME__*/", vue3RuntimeJS,
	)
	return replacer.Replace(reportHTMLTemplate), nil
}

func escapeMDTableCell(s string) string {
	s = strings.ReplaceAll(s, "\r\n", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "|", `\|`)
	return strings.TrimSpace(s)
}

// renderReportMarkdown renders a clean Markdown diff report suitable for release tickets, Wiki, and GitLab MRs.
func renderReportMarkdown(data *ReportData) string {
	var b strings.Builder
	meta := data.Meta

	modeLabel := "只读预览（未执行 SQL）"
	if meta.Sync {
		if meta.FailedCount > 0 {
			modeLabel = fmt.Sprintf("已同步（失败 %d）", meta.FailedCount)
		} else {
			modeLabel = "已同步（全部成功）"
		}
	}

	destLabel := meta.DestDB
	if destLabel == "" {
		destLabel = meta.Dest
	}
	fmt.Fprintf(&b, "# MySQL Schema 差异报告：%s\n\n", destLabel)
	fmt.Fprintf(&b, "> **运行模式**：%s | **检查时间**：%s ~ %s | **耗时**：%s\n\n", modeLabel, meta.StartTime, meta.EndTime, meta.Duration)

	b.WriteString("## 1. 对比概要\n\n")
	b.WriteString("| 项 | 内容 |\n| --- | --- |\n")
	fmt.Fprintf(&b, "| 数据源 Source（期望） | `%s` |\n", escapeMDTableCell(meta.Source))
	fmt.Fprintf(&b, "| 目标库 Dest（待检/待同步） | `%s` |\n", escapeMDTableCell(meta.Dest))
	if meta.ConfigPath != "" {
		fmt.Fprintf(&b, "| 配置文件 | `%s` |\n", escapeMDTableCell(meta.ConfigPath))
	}
	changedTables := meta.ChangedTableCount
	if changedTables == 0 {
		changedTables = meta.ChangedCount
	}
	fmt.Fprintf(&b, "| 表检查统计 | 共检查 **%d** 张：差异 **%d** 张（新建 %d / 修改 %d / 删除 %d），一致 **%d** 张，目标库多出项 **%d** 项 |\n",
		meta.CheckedCount, changedTables, meta.CreateCount, meta.AlterCount, meta.DropCount, meta.UnchangedCount, meta.ExtraDestCount)
	fmt.Fprintf(&b, "| 开关参数 | `sync=%t`, `drop=%t`, `field_order=%t`, `single_schema_change=%t` |\n\n",
		meta.Sync, meta.Drop, meta.FieldOrder, meta.SingleSchemaChange)

	b.WriteString("## 2. 差异详情\n\n")
	if len(data.Tables) == 0 {
		b.WriteString("**表结构完全一致，无待同步差异。**\n\n")
	} else {
		b.WriteString("| # | 表名 | 变更类型 | 风险/分类标签 | 同步状态 |\n| --- | --- | --- | --- | --- |\n")
		for _, tb := range data.Tables {
			var tagLabels []string
			for _, tg := range tb.Tags {
				tagLabels = append(tagLabels, tg.Label)
			}
			tagStr := "-"
			if len(tagLabels) > 0 {
				tagStr = strings.Join(tagLabels, " / ")
			}
			fmt.Fprintf(&b, "| %d | `%s` | `%s` | %s | %s |\n",
				tb.Index, escapeMDTableCell(tb.Name), tb.AlterType, escapeMDTableCell(tagStr), tb.SyncStatus)
		}
		b.WriteString("\n### 汇总可执行 SQL\n\n```sql\n")
		var allSQLs []string
		for _, tb := range data.Tables {
			if len(tb.SQLs) == 0 {
				continue
			}
			allSQLs = append(allSQLs, fmt.Sprintf("-- Table: %s (%s)\n%s", tb.Name, tb.AlterType, strings.Join(tb.SQLs, "\n\n")))
		}
		b.WriteString(strings.Join(allSQLs, "\n\n"))
		b.WriteString("\n```\n\n")

		b.WriteString("### 逐表变更与行级 Diff\n\n")
		for _, tb := range data.Tables {
			fmt.Fprintf(&b, "#### %d. `%s` (`%s`)\n\n", tb.Index, tb.Name, tb.AlterType)
			for _, tg := range tb.Tags {
				if tg.Level == "warn" || tg.Level == "danger" {
					fmt.Fprintf(&b, "- **%s**：%s\n", tg.Label, tg.Detail)
				}
			}
			if tb.SyncError != "" {
				fmt.Fprintf(&b, "- **执行错误**：`%s`\n", tb.SyncError)
			}
			if len(tb.SQLs) > 0 {
				b.WriteString("\n```sql\n")
				b.WriteString(strings.Join(tb.SQLs, "\n\n"))
				b.WriteString("\n```\n")
			}
			if diffBlock := formatMarkdownUnifiedDiff(tb.DiffRows); diffBlock != "" {
				b.WriteString("\n<details>\n<summary>查看 DDL 行级 Diff</summary>\n\n```diff\n")
				b.WriteString(diffBlock)
				b.WriteString("\n```\n\n</details>\n")
			}
			b.WriteString("\n")
		}
	}

	if len(data.ExtraDestItems) > 0 {
		b.WriteString("## 3. 目标库多出项（只读核对，未包含在上线 SQL 中）\n\n")
		b.WriteString("| 表名 | 类型 | 对象名 | 参考清理 SQL |\n| --- | --- | --- | --- |\n")
		for _, item := range data.ExtraDestItems {
			fmt.Fprintf(&b, "| `%s` | `%s` | `%s` | `%s` |\n",
				escapeMDTableCell(item.Table), escapeMDTableCell(item.Kind), escapeMDTableCell(item.Name), escapeMDTableCell(item.DropSQL))
		}
		b.WriteString("\n")
	}

	var unchanged []string
	for _, ct := range data.CheckedTables {
		if ct.Status == "unchanged" {
			unchanged = append(unchanged, "`"+ct.Name+"`")
		}
	}
	if len(unchanged) > 0 {
		fmt.Fprintf(&b, "<details>\n<summary>已检查且无差异的表（%d 张）</summary>\n\n%s\n\n</details>\n",
			len(unchanged), strings.Join(unchanged, "、"))
	}

	return b.String()
}

func formatMarkdownUnifiedDiff(rows []DiffRow) string {
	var lines []string
	for _, r := range rows {
		switch r.Type {
		case "equal":
			lines = append(lines, "  "+r.SourceText)
		case "del":
			lines = append(lines, "- "+r.DestText)
		case "add":
			lines = append(lines, "+ "+r.SourceText)
		case "modify":
			lines = append(lines, "- "+r.DestText)
			lines = append(lines, "+ "+r.SourceText)
		}
	}
	return strings.Join(lines, "\n")
}

// formatSummaryText formats a compact CLI summary with report file paths for quick inspection or agent consumption.
func formatSummaryText(data *ReportData, htmlPath, mdPath string) string {
	var b strings.Builder
	m := data.Meta
	changedTables := m.ChangedTableCount
	if changedTables == 0 {
		changedTables = m.ChangedCount
	}

	fmt.Fprintf(&b, "Source: %s\n", m.Source)
	fmt.Fprintf(&b, "Dest:   %s\n", m.Dest)
	fmt.Fprintf(&b, "Result: checked=%d changed=%d(create=%d,alter=%d,drop=%d) unchanged=%d extra_dest=%d sync=%t duration=%s\n",
		m.CheckedCount, changedTables, m.CreateCount, m.AlterCount, m.DropCount, m.UnchangedCount, m.ExtraDestCount, m.Sync, m.Duration)

	if len(data.Tables) == 0 {
		b.WriteString("Status: no table change\n")
	} else {
		b.WriteString("Tables:\n")
		for _, tb := range data.Tables {
			var labels []string
			for _, tg := range tb.Tags {
				labels = append(labels, tg.Label)
			}
			line := fmt.Sprintf("  - %s [%s]", tb.Name, tb.AlterType)
			if len(labels) > 0 {
				line += " tags=" + strings.Join(labels, ",")
			}
			if tb.CommentOnly {
				line += " (comment_only)"
			}
			if tb.SyncError != "" {
				line += " err=" + tb.SyncError
			}
			b.WriteString(line + "\n")
		}
	}

	if len(data.ExtraDestItems) > 0 {
		b.WriteString("ExtraDest:\n")
		for _, item := range data.ExtraDestItems {
			fmt.Fprintf(&b, "  - %s [%s] %s\n", item.Table, item.Kind, item.Name)
		}
	}

	if htmlPath != "" {
		fmt.Fprintf(&b, "HTML: %s\n", htmlPath)
	}
	if mdPath != "" {
		fmt.Fprintf(&b, "MD:   %s\n", mdPath)
	}
	return b.String()
}
