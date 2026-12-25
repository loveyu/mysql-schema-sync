package internal

import (
	"flag"
	"fmt"
	"html"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

type statics struct {
	timer          *myTimer
	Config         *Config
	tables         []*tableStatics
	checkedTables  []CheckedTableItem
	extraDestItems []ExtraDestItem
}

type tableStatics struct {
	timer       *myTimer
	table       string
	alter       *TableAlterData
	alterRet    error
	schemaAfter string
}

func newStatics(cfg *Config) *statics {
	return &statics{
		timer:          newMyTimer(),
		tables:         make([]*tableStatics, 0),
		checkedTables:  make([]CheckedTableItem, 0),
		extraDestItems: make([]ExtraDestItem, 0),
		Config:         cfg,
	}
}

func (s *statics) addCheckedTable(name, status string) {
	s.checkedTables = append(s.checkedTables, CheckedTableItem{
		Name:   name,
		Status: status,
	})
}

func (s *statics) addExtraDestItems(items []ExtraDestItem) {
	if len(items) == 0 {
		return
	}
	s.extraDestItems = append(s.extraDestItems, items...)
}

func (s *statics) newTableStatics(table string, sd *TableAlterData, index int) *tableStatics {
	ts := &tableStatics{
		timer: newMyTimer(),
		table: table,
		alter: sd,
	}
	if sd.Type == alterTypeNo {
		return ts
	}
	if s.Config.SingleSchemaChange {
		sds := sd.Split()
		nts := &tableStatics{}
		*nts = *ts
		nts.alter = sds[index]
		s.tables = append(s.tables, nts)
	} else {
		s.tables = append(s.tables, ts)
	}
	return ts
}

// buildReportData assembles the structured JSON payload for the interactive Vue 3 HTML report.
func (s *statics) buildReportData(cfg *Config, reportPath string) *ReportData {
	hostName, _ := os.Hostname()

	// Sort changed tables stably by table name for deterministic rendering.
	sortedTables := make([]*tableStatics, len(s.tables))
	copy(sortedTables, s.tables)
	sort.SliceStable(sortedTables, func(i, j int) bool {
		return sortedTables[i].table < sortedTables[j].table
	})

	sortedChecked := make([]CheckedTableItem, len(s.checkedTables))
	copy(sortedChecked, s.checkedTables)
	sort.SliceStable(sortedChecked, func(i, j int) bool {
		return sortedChecked[i].Name < sortedChecked[j].Name
	})

	sortedExtra := make([]ExtraDestItem, len(s.extraDestItems))
	copy(sortedExtra, s.extraDestItems)
	sort.SliceStable(sortedExtra, func(i, j int) bool {
		if sortedExtra[i].Table != sortedExtra[j].Table {
			return sortedExtra[i].Table < sortedExtra[j].Table
		}
		if sortedExtra[i].Kind != sortedExtra[j].Kind {
			return sortedExtra[i].Kind < sortedExtra[j].Kind
		}
		return sortedExtra[i].Name < sortedExtra[j].Name
	})

	unchangedCount := 0
	for _, ct := range sortedChecked {
		if ct.Status == "unchanged" {
			unchangedCount++
		}
	}

	var createCount, alterCount, dropCount int
	changedTableSet := make(map[string]struct{}, len(sortedTables))
	reportTables := make([]ReportTableDiff, 0, len(sortedTables))
	for idx, tb := range sortedTables {
		changedTableSet[tb.table] = struct{}{}
		alterTypeStr := tb.alter.Type.String()
		switch tb.alter.Type {
		case alterTypeCreate:
			createCount++
		case alterTypeAlter:
			alterCount++
		case alterTypeDropTable:
			dropCount++
		}

		syncStatus := "preview"
		syncErr := ""
		if cfg.Sync {
			if tb.alterRet == nil {
				syncStatus = "success"
			} else {
				syncStatus = "failed"
				syncErr = tb.alterRet.Error()
			}
		}

		var srcRaw, dstRaw string
		var relTables []string
		if tb.alter.SchemaDiff != nil {
			if tb.alter.SchemaDiff.Source != nil {
				srcRaw = tb.alter.SchemaDiff.Source.SchemaRaw
			}
			if tb.alter.SchemaDiff.Dest != nil {
				dstRaw = tb.alter.SchemaDiff.Dest.SchemaRaw
			}
			relTables = tb.alter.SchemaDiff.RelationTables()
		}

		tags, commentOnly := analyzeTableRiskTags(tb.alter, cfg)
		hasWarn, hasDanger := false, false
		for _, tg := range tags {
			if tg.Level == "warn" {
				hasWarn = true
			}
			if tg.Level == "danger" {
				hasDanger = true
			}
		}

		cleanSQLs := make([]string, 0, len(tb.alter.SQL))
		for _, stmt := range tb.alter.SQL {
			stmt = strings.TrimSpace(stmt)
			if stmt == "" {
				continue
			}
			if !strings.HasSuffix(stmt, ";") {
				stmt += ";"
			}
			cleanSQLs = append(cleanSQLs, stmt)
		}

		reportTables = append(reportTables, ReportTableDiff{
			Index:          idx + 1,
			Name:           tb.table,
			AlterType:      alterTypeStr,
			Comment:        strings.TrimSpace(tb.alter.Comment),
			RelationTables: relTables,
			SyncStatus:     syncStatus,
			SyncError:      syncErr,
			Duration:       tb.timer.usedSecond(),
			SQLs:           cleanSQLs,
			RawSQLBlock:    tb.alter.String(),
			SourceSchema:   srcRaw,
			DestSchema:     dstRaw,
			SchemaAfter:    tb.schemaAfter,
			DiffRows:       computeSchemaDiff(dstRaw, srcRaw),
			Tags:           tags,
			CommentOnly:    commentOnly,
			HasWarning:     hasWarn,
			HasDanger:      hasDanger,
		})
	}

	checkedCount := len(sortedChecked)
	if checkedCount == 0 && len(reportTables) > 0 {
		checkedCount = len(reportTables)
	}

	return &ReportData{
		Meta: ReportMeta{
			Version:            Version,
			Source:             dsnShort(cfg.SourceDSN),
			Dest:               dsnShort(cfg.DestDSN),
			SourceDB:           dsnDBName(cfg.SourceDSN),
			DestDB:             dsnDBName(cfg.DestDSN),
			ConfigPath:         cfg.ConfigPath,
			ReportPath:         reportPath,
			HostName:           hostName,
			StartTime:          s.timer.start.Format(timeFormatStd),
			EndTime:            s.timer.end.Format(timeFormatStd),
			Duration:           s.timer.usedSecond(),
			Sync:               cfg.Sync,
			Drop:               cfg.Drop,
			FieldOrder:         cfg.FieldOrder,
			SingleSchemaChange: cfg.SingleSchemaChange,
			CheckedCount:       checkedCount,
			ChangedCount:       len(reportTables),
			ChangedTableCount:  len(changedTableSet),
			UnchangedCount:     unchangedCount,
			ExtraDestCount:     len(sortedExtra),
			FailedCount:        s.alterFailedNum(),
			CreateCount:        createCount,
			AlterCount:         alterCount,
			DropCount:          dropCount,
		},
		CheckedTables:  sortedChecked,
		Tables:         reportTables,
		ExtraDestItems: sortedExtra,
	}
}

// toHTML renders a lightweight script-free HTML body for email notifications.
func (s *statics) toHTML() string {
	code := "<h2>运行结果</h2>\n"
	code += "<h3>Tables</h3>\n"
	code += `<table class='tb_1'>
		<thead>
			<tr>
			<th width="60px">序号</th>
			<th>Table </th>
			<th>同步(alter) 结果</th>
			<th>耗时</th>
			</tr>
		</thead><tbody>
		`
	for idx, tb := range s.tables {
		code += "<tr>"
		code += "<td>" + strconv.Itoa(idx+1) + "</td>\n"
		code += "<td><a href='#detail_" + html.EscapeString(tb.table) + "'>" + html.EscapeString(tb.table) + "</a></td>\n"
		code += "<td>"
		if s.Config.Sync {
			if tb.alterRet == nil {
				code += "<font color=green>成功</font>"
			} else {
				code += "<font color=red>失败：" + html.EscapeString(tb.alterRet.Error()) + "</font>"
			}
		} else {
			code += "未同步"
		}
		code += "</td>\n"
		code += "<td>" + tb.timer.usedSecond() + "</td>\n"
		code += "</tr>\n"
	}
	code += "</tbody></table>\n<h3>SQLs</h3>\n<pre>"
	for _, tb := range s.tables {
		code += "<a name='detail_" + html.EscapeString(tb.table) + "'></a>"
		code += html.EscapeString(tb.alter.String()) + "\n\n"
	}
	code += "</pre>\n\n"

	code += "<h3>详情</h3>\n"
	code += `<table class='tb_1'>
		<thead>
			<tr>
			<th width="40px">序号</th>
			<th width="80px">Table</th>
			<th>&nbsp;</th>
			<th>&nbsp;</th>
			</tr>
		</thead><tbody>
		`
	for idx, tb := range s.tables {
		code += "<tr>"
		code += "<th rowspan=2>" + strconv.Itoa(idx+1) + "</th>\n"
		code += "<td rowspan=2>" + html.EscapeString(tb.table) + "<br/><br/>"
		if s.Config.Sync {
			if tb.alterRet == nil {
				code += "<font color=green>成功</font>"
			} else {
				code += "<font color=red>失败：" + html.EscapeString(tb.alterRet.Error()) + "</font>"
			}
		} else {
			code += "未同步"
		}
		code += "</td>\n"
		code += "<td valign=top><b>数据源 Schema:</b><br/>"
		if len(tb.alter.SchemaDiff.Source.SchemaRaw) == 0 {
			code += "<font color=red>在源数据源不存在，在目标数据库存在</font>"
		} else {
			code += htmlPre(tb.alter.SchemaDiff.Source.SchemaRaw)
		}
		code += "</td>\n"

		code += "<td valign=top><b>目标 Schema:</b><br/>"
		if len(tb.alter.SchemaDiff.Dest.SchemaRaw) == 0 {
			code += "不存在"
		} else {
			code += htmlPre(tb.alter.SchemaDiff.Dest.SchemaRaw)
		}
		code += "</td>\n"
		code += "</tr>\n"

		code += "<tr>\n"
		code += "<td valign=top><b>请在目标库执行如下 SQL:</b><br/>"
		code += htmlPre(strings.Join(tb.alter.SQL, "\n\n"))
		code += "</td>\n"
		code += "<td valign=top>"
		if s.Config.Sync {
			code += "<b>执行后:</b><br/>" + htmlPre(tb.schemaAfter)
		}
		code += "</td>\n"
		code += "</tr>\n"
	}
	code += "</tbody></table>\n"
	return code
}

func (s *statics) alterFailedNum() int {
	n := 0
	for _, tb := range s.tables {
		if tb.alterRet != nil {
			n++
		}
	}
	return n
}

func (s *statics) sendMailNotice(cfg *Config) {
	alterTotal := len(s.tables)
	reportPath := resolveHTMLReportPath(cfg)

	title := "[mysql_schema_sync][" + dsnShort(cfg.DestDSN) + "]"
	if alterTotal < 1 {
		title += "无表结构变化"
	} else {
		title += strconv.Itoa(alterTotal) + "张表发生变化"
	}
	if !s.Config.Sync {
		title += "[preview]"
	}
	if s.Config.Sync {
		if fn := s.alterFailedNum(); fn > 0 {
			title += " [失败-" + strconv.Itoa(fn) + "]"
		}
	}

	// Always generate the full interactive Vue 3 HTML report (even when zero tables changed).
	reportData := s.buildReportData(cfg, reportPath)
	reportHTML, err := renderReportHTML(reportData, title)
	writtenHTML := ""
	if err != nil {
		log.Println("render html report failed:", err)
	} else if err := writeHTMLResultTo(reportPath, reportHTML); err == nil {
		writtenHTML = reportPath
		if cfg.OpenReport {
			openReportFile(reportPath)
		}
	}

	writtenMD := ""
	if mdPath := resolveMarkdownReportPath(cfg); mdPath != "" {
		mdContent := renderReportMarkdown(reportData)
		if err := writeReportFileAtomic(mdPath, mdContent, "markdown result:"); err == nil {
			writtenMD = mdPath
		}
	}

	if cfg.Quiet {
		fmt.Print(formatSummaryText(reportData, writtenHTML, writtenMD))
	}

	if alterTotal < 1 {
		log.Println("no table change, skip send mail")
		if cfg.HTTPAddress != "" {
			startWebServer(cfg.HTTPAddress, reportPath)
		}
		return
	}

	if cfg.Email != nil {
		body := `<!DOCTYPE html><html><head><meta charset="utf-8"><style>
.tb_1,.tb_1 td,.tb_1 th{border: 1px solid;border-collapse: collapse;}
.tb_1 thead{ background-color: #e0e0e0;}
</style></head><body>`

		if !s.Config.Sync {
			body += "<font color=red>所有 SQL 均未执行!</font>\n"
		}

		hostName, _ := os.Hostname()
		body += "<h2>任务信息</h2>\n<pre>"
		body += " 数据源：" + html.EscapeString(dsnShort(cfg.SourceDSN)) + "\n"
		body += "   目标：" + html.EscapeString(dsnShort(cfg.DestDSN)) + "\n"
		body += " 有变化：" + strconv.Itoa(len(s.tables)) + " 张表/条语句\n"
		body += "<font color=green>是否同步：" + fmt.Sprintf("%t", s.Config.Sync) + "</font>\n"
		if s.Config.Sync {
			fn := s.alterFailedNum()
			body += "<font color=red>失败数 : " + strconv.Itoa(fn) + "</font>\n"
		}
		body += "\n"
		body += "  主机名： " + html.EscapeString(hostName) + "\n"
		body += "开始时间： " + s.timer.start.Format(timeFormatStd) + "\n"
		body += "截止时间： " + s.timer.end.Format(timeFormatStd) + "\n"
		body += "运行耗时： " + s.timer.usedSecond() + "\n"
		body += "</pre>\n"
		body += s.toHTML()
		body += "</body></html>"

		cfg.Email.SendMail(title, body)
	}

	if cfg.HTTPAddress != "" {
		startWebServer(cfg.HTTPAddress, reportPath)
	}
}

func startWebServer(addr string, reportPath string) {
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		bf, err := os.ReadFile(reportPath)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(bf)
	})
	log.Printf("http://%s", addr)
	log.Println("Press Ctrl-C to terminate the program")
	ser := &http.Server{
		Addr:              addr,
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	log.Println(ser.ListenAndServe())
}

// writeHTMLResultTo writes the report atomically with 0600 permissions to avoid world-readable leaks
// and symlink overwrite attacks in shared temporary directories.
func writeHTMLResultTo(fp string, str string) error {
	return writeReportFileAtomic(fp, str, "html result:")
}

func writeReportFileAtomic(fp string, str string, logPrefix string) error {
	dir := filepath.Dir(fp)
	tmpFile, err := os.CreateTemp(dir, ".mysql-schema-sync-*.tmp")
	if err != nil {
		log.Println(logPrefix, fp, err)
		return err
	}
	tmpPath := tmpFile.Name()
	cleanup := func() {
		_ = tmpFile.Close()
		_ = os.Remove(tmpPath)
	}
	if err := tmpFile.Chmod(0600); err != nil {
		cleanup()
		log.Println(logPrefix, fp, err)
		return err
	}
	if _, err := tmpFile.WriteString(str); err != nil {
		cleanup()
		log.Println(logPrefix, fp, err)
		return err
	}
	if err := tmpFile.Close(); err != nil {
		_ = os.Remove(tmpPath)
		log.Println(logPrefix, fp, err)
		return err
	}
	if err := os.Rename(tmpPath, fp); err != nil {
		_ = os.Remove(tmpPath)
		log.Println(logPrefix, fp, err)
		return err
	}
	log.Println(logPrefix, fp, nil)
	return nil
}

func init() {
	flag.StringVar(&htmlResultPath, "html", "", "html result file path")
	flag.StringVar(&mdResultPath, "md", "", "markdown result file path (use 'auto' for default temp path)")
}

var htmlResultPath string
var mdResultPath string
