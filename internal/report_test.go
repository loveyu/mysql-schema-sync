package internal

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDsnShortAndDBName(t *testing.T) {
	tests := []struct {
		name      string
		dsn       string
		wantShort string
		wantDB    string
	}{
		{
			name:      "password containing @ must not leak",
			dsn:       "irc-main:irc@zzc1234@(mysql-main.dev:3306)/zuzuche_ccc_db",
			wantShort: "(mysql-main.dev:3306)/zuzuche_ccc_db",
			wantDB:    "zuzuche_ccc_db",
		},
		{
			name:      "password with multiple @ signs",
			dsn:       "user:p@ss@word@(10.0.0.1:6033)/app_db?charset=utf8mb4",
			wantShort: "(10.0.0.1:6033)/app_db?charset=utf8mb4",
			wantDB:    "app_db",
		},
		{
			name:      "standard dsn without @ in password",
			dsn:       "root:123456@(127.0.0.1:3306)/xihe_schedule_test",
			wantShort: "(127.0.0.1:3306)/xihe_schedule_test",
			wantDB:    "xihe_schedule_test",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := dsnShort(tt.dsn); got != tt.wantShort {
				t.Errorf("dsnShort(%q) = %q, want %q", tt.dsn, got, tt.wantShort)
			}
			if got := dsnDBName(tt.dsn); got != tt.wantDB {
				t.Errorf("dsnDBName(%q) = %q, want %q", tt.dsn, got, tt.wantDB)
			}
		})
	}
}

func TestAnalyzeTableRiskTagsAndExtraDest(t *testing.T) {
	srcSchema := "CREATE TABLE `cms_article_tbl` (\n" +
		"  `aid` int(11) NOT NULL AUTO_INCREMENT,\n" +
		"  `atkey` varchar(150) NOT NULL,\n" +
		"  `status` tinyint(3) unsigned NOT NULL DEFAULT '1' COMMENT '1有效0无效',\n" +
		"  PRIMARY KEY (`aid`),\n" +
		"  UNIQUE KEY `cms_article_tbl_atkey_IDX` (`atkey`)\n" +
		")"

	dstSchema := "CREATE TABLE `cms_article_tbl` (\n" +
		"  `aid` int(11) NOT NULL AUTO_INCREMENT,\n" +
		"  `atkey` varchar(150) NOT NULL DEFAULT '',\n" +
		"  `status` tinyint(3) unsigned NOT NULL DEFAULT '1',\n" +
		"  `legacy_col` varchar(32) DEFAULT NULL,\n" +
		"  PRIMARY KEY (`aid`),\n" +
		"  UNIQUE KEY `idx_atkey_IDX` (`atkey`)\n" +
		")"

	cfg := &Config{Drop: false}
	sc := &SchemaSync{Config: cfg}
	alter := sc.getAlterDataBySchema("cms_article_tbl", srcSchema, dstSchema, cfg)
	if alter.Type != alterTypeAlter {
		t.Fatalf("expected alterTypeAlter, got %v", alter.Type)
	}

	tags, commentOnly := analyzeTableRiskTags(alter, cfg)
	if commentOnly {
		t.Errorf("expected commentOnly=false because index and default changed")
	}

	labels := make(map[string]bool)
	for _, tg := range tags {
		labels[tg.Label] = true
	}
	if !labels["疑似重复索引"] {
		t.Errorf("expected tag '疑似重复索引', got %+v", tags)
	}
	if !labels["移除默认值"] {
		t.Errorf("expected tag '移除默认值', got %+v", tags)
	}
	if !labels["仅注释变化"] {
		t.Errorf("expected tag '仅注释变化' for status column, got %+v", tags)
	}

	extras := collectExtraDestItems("cms_article_tbl", alter.SchemaDiff, cfg)
	if len(extras) != 2 {
		t.Fatalf("expected 2 extra dest items (legacy_col + idx_atkey_IDX), got %d: %+v", len(extras), extras)
	}
}

func TestAnalyzeRiskTagsRespectsAlterIgnoreAndCommentDropWord(t *testing.T) {
	srcSchema := "CREATE TABLE `route_tbl` (\n" +
		"  `id` int(10) unsigned NOT NULL AUTO_INCREMENT,\n" +
		"  `ignored_col` varchar(50) NOT NULL,\n" +
		"  `status` tinyint(3) unsigned NOT NULL DEFAULT '1' COMMENT 'user drop rate',\n" +
		"  PRIMARY KEY (`id`)\n" +
		")"
	dstSchema := "CREATE TABLE `route_tbl` (\n" +
		"  `id` int(10) unsigned NOT NULL AUTO_INCREMENT,\n" +
		"  `ignored_col` varchar(50) DEFAULT NULL,\n" +
		"  `status` tinyint(3) unsigned NOT NULL DEFAULT '1',\n" +
		"  PRIMARY KEY (`id`)\n" +
		")"

	cfg := &Config{
		AlterIgnore: map[string]*AlterIgnoreTable{
			"route_tbl": {Column: []string{"ignored_col"}},
		},
	}
	sc := &SchemaSync{Config: cfg}
	alter := sc.getAlterDataBySchema("route_tbl", srcSchema, dstSchema, cfg)
	tags, commentOnly := analyzeTableRiskTags(alter, cfg)
	if !commentOnly {
		t.Errorf("expected commentOnly=true when non-comment column is ignored and comment contains 'drop ', got tags=%+v", tags)
	}
	for _, tg := range tags {
		if tg.Label == "NULL → NOT NULL" || tg.Label == "含 DROP 操作" {
			t.Errorf("unexpected false-positive tag %+v", tg)
		}
	}
}

func TestRenderReportHTML_PlaceholderAndScriptEscape(t *testing.T) {
	dest := "CREATE TABLE `t` (\n  `a` int NOT NULL,\n  `b` varchar(20) DEFAULT NULL\n)"
	src := "CREATE TABLE `t` (\n  `a` int NOT NULL DEFAULT '0',\n  `b` varchar(20) DEFAULT NULL,\n  `c` text COMMENT '/*__VUE3_RUNTIME__*/ <!-- </script><script>alert(1)</script> -->'\n)"

	rows := computeSchemaDiff(dest, src)
	if len(rows) == 0 {
		t.Fatal("expected non-empty diff rows")
	}

	cfg := &Config{
		SourceDSN:  "irc-main:irc@secret@(dev:3306)/demo_db",
		DestDSN:    "prod:p@ss@(prod:6033)/demo_db",
		ConfigPath: "/tmp/demo_db.json",
	}
	scs := newStatics(cfg)
	scs.addCheckedTable("t", "changed")
	scs.timer.stop()

	data := scs.buildReportData(cfg, "/tmp/demo.html")
	data.Tables = []ReportTableDiff{{
		Index:        1,
		Name:         "t",
		AlterType:    "alter",
		SourceSchema: src,
		DestSchema:   dest,
		DiffRows:     rows,
		SQLs:         []string{"ALTER TABLE `t` ADD `c` text COMMENT '/*__VUE3_RUNTIME__*/ <!-- </script> -->';"},
	}}
	htmlOut, err := renderReportHTML(data, "Demo __REPORT_DATA_JSON__ Report")
	if err != nil {
		t.Fatalf("renderReportHTML failed: %v", err)
	}
	if !strings.Contains(htmlOut, "<!DOCTYPE html>") || !strings.Contains(htmlOut, `<meta charset="utf-8">`) {
		t.Errorf("expected valid UTF-8 HTML document")
	}
	if strings.Contains(htmlOut, "secret@") || strings.Contains(htmlOut, "irc@secret") {
		t.Errorf("password leaked in rendered HTML")
	}
	if strings.Contains(htmlOut, "</script><script>alert(1)") {
		t.Errorf("unescaped </script> found in embedded JSON")
	}
	if strings.Contains(htmlOut, `"Demo __REPORT_DATA_JSON__ Report"`) {
		t.Errorf("unexpected replacement corruption in title")
	}
	// Verify JSON payload stays intact and was not corrupted by secondary /*__VUE3_RUNTIME__*/ substitution.
	start := strings.Index(htmlOut, `<script id="report-data" type="application/json">`)
	end := strings.Index(htmlOut[start:], "</script>")
	if start < 0 || end < 0 {
		t.Fatal("report-data script block missing or prematurely closed")
	}
	jsonBlock := htmlOut[start+len(`<script id="report-data" type="application/json">`) : start+end]
	if strings.Contains(jsonBlock, "<!--") || strings.Contains(jsonBlock, "-->") {
		t.Errorf("unescaped HTML comment sequence found inside JSON script block")
	}
	if !strings.Contains(jsonBlock, "/*__VUE3_RUNTIME__*/") {
		t.Errorf("placeholder literal inside user DDL comment was corrupted by secondary replacement")
	}
}

func TestWriteHTMLResultAtomicAndPermissions(t *testing.T) {
	dir := t.TempDir()
	victim := filepath.Join(dir, "victim.txt")
	if err := os.WriteFile(victim, []byte("keep-me"), 0600); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(dir, "report.html")
	if err := os.Symlink(victim, target); err != nil {
		t.Fatal(err)
	}

	if err := writeHTMLResultTo(target, "<html>ok</html>"); err != nil {
		t.Fatalf("writeHTMLResultTo failed: %v", err)
	}

	// Symlink target victim must remain untouched (atomic rename replaces symlink itself).
	victimContent, err := os.ReadFile(victim)
	if err != nil || string(victimContent) != "keep-me" {
		t.Fatalf("symlink victim was overwritten: %q, err=%v", string(victimContent), err)
	}

	info, err := os.Lstat(target)
	if err != nil {
		t.Fatalf("lstat target failed: %v", err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		t.Errorf("expected regular file replacing symlink")
	}
	if perm := info.Mode().Perm(); perm != 0600 {
		t.Errorf("expected file perm 0600, got %04o", perm)
	}
}

func TestResolveHTMLReportPath(t *testing.T) {
	oldPath := htmlResultPath
	defer func() { htmlResultPath = oldPath }()

	htmlResultPath = ""
	p1 := resolveHTMLReportPath(&Config{ConfigPath: "/data/cfg/irc_tech_center_db.json"})
	if !strings.HasSuffix(p1, "mysql-schema-sync_irc_tech_center_db.html") {
		t.Errorf("unexpected default path from config: %s", p1)
	}

	p2 := resolveHTMLReportPath(&Config{DestDSN: "u:p@(host:3306)/zuzuche_ccc_db"})
	if !strings.HasSuffix(p2, "mysql-schema-sync_zuzuche_ccc_db.html") {
		t.Errorf("unexpected default path from dest dsn: %s", p2)
	}

	htmlResultPath = "/tmp/custom.html"
	if p3 := resolveHTMLReportPath(&Config{}); p3 != "/tmp/custom.html" {
		t.Errorf("expected explicit -html path, got %s", p3)
	}
}

func TestRemoveTableSchemaConfigWithEngineInColumnOrComment(t *testing.T) {
	raw := "CREATE TABLE `t_car` (\n" +
		"  `id` bigint(20) NOT NULL AUTO_INCREMENT,\n" +
		"  `ENGINE_TYPE` varchar(32) NOT NULL DEFAULT '' COMMENT 'ENGINE 型号',\n" +
		"  `status` tinyint(4) NOT NULL DEFAULT '1',\n" +
		"  PRIMARY KEY (`id`),\n" +
		"  KEY `idx_engine` (`ENGINE_TYPE`)\n" +
		") ENGINE=InnoDB AUTO_INCREMENT=12 DEFAULT CHARSET=utf8mb4 COMMENT='车辆表'"

	cleaned := RemoveTableSchemaConfig(raw)
	if !strings.Contains(cleaned, "`ENGINE_TYPE`") || !strings.Contains(cleaned, "`idx_engine`") {
		t.Fatalf("RemoveTableSchemaConfig truncated table body containing ENGINE: %s", cleaned)
	}
	if strings.Contains(cleaned, "ENGINE=InnoDB") {
		t.Errorf("expected trailing table ENGINE clause to be stripped: %s", cleaned)
	}
	parsed := ParseSchema(cleaned)
	if _, ok := parsed.Fields.Get("status"); !ok {
		t.Errorf("expected column 'status' after ENGINE_TYPE to be parsed")
	}
	if _, ok := parsed.IndexAll["idx_engine"]; !ok {
		t.Errorf("expected index 'idx_engine' to be parsed")
	}
}

func TestFieldInfoStringEscapingAndDefaultGenerated(t *testing.T) {
	defVal := `O'Brien\path`
	f := &FieldInfo{
		ColumnName:    "label",
		ColumnType:    "varchar(100)",
		DataType:      "varchar",
		IsNullAble:    "NO",
		ColumnDefault: &defVal,
		Extra:         "DEFAULT_GENERATED on update CURRENT_TIMESTAMP",
		ColumnComment: "owner's label",
	}
	got := f.String()
	if !strings.Contains(got, `DEFAULT 'O''Brien\\path'`) {
		t.Errorf("expected escaped default value, got: %s", got)
	}
	if strings.Contains(got, "DEFAULT_GENERATED") {
		t.Errorf("expected MySQL 8 DEFAULT_GENERATED to be stripped, got: %s", got)
	}
	if !strings.Contains(got, "ON UPDATE CURRENT_TIMESTAMP") {
		t.Errorf("expected ON UPDATE CURRENT_TIMESTAMP to be preserved, got: %s", got)
	}
}

func TestConfigStringMasksSecrets(t *testing.T) {
	cfg := &Config{
		SourceDSN: "user:s@cr@t@(10.0.0.1:3306)/src_db",
		DestDSN:   "prod:top_secret@(10.0.0.2:3306)/dst_db",
		Email: &EmailStruct{
			SMTPHost: "smtp.example.com:465",
			From:     "bot@example.com",
			Password: "mail-secret-password",
		},
	}
	out := cfg.String()
	for _, secret := range []string{"s@cr@t", "top_secret", "mail-secret-password"} {
		if strings.Contains(out, secret) {
			t.Errorf("Config.String() leaked secret %q: %s", secret, out)
		}
	}
}

func TestSimpleMatchEscapesRegexMeta(t *testing.T) {
	if simpleMatch("a.b", "axb") {
		t.Errorf("expected 'a.b' not to match 'axb'")
	}
	if !simpleMatch("order_*", "order_2026") {
		t.Errorf("expected wildcard 'order_*' to match 'order_2026'")
	}
}

func TestMailBodyHTMLStructure(t *testing.T) {
	in := "<!DOCTYPE html><html><head><meta charset=\"utf-8\"></head><body><p>ok</p></body></html>"
	out := mailBody(in)
	if !strings.HasPrefix(out, "<!DOCTYPE html>") {
		t.Errorf("expected mailBody to preserve leading DOCTYPE, got prefix: %.40s", out)
	}
	if !strings.HasSuffix(out, "</html>") {
		t.Errorf("expected mailBody to preserve trailing </html>, got suffix: %s", out[len(out)-40:])
	}
	if strings.Contains(out, "<sTyle") {
		t.Errorf("expected normalized lowercase <style> tag")
	}
}

func TestFieldInfoEqualsNormalizesDefaultGenerated(t *testing.T) {
	def := "CURRENT_TIMESTAMP"
	mysql8 := &FieldInfo{
		ColumnName:    "created_at",
		ColumnType:    "timestamp",
		DataType:      "timestamp",
		IsNullAble:    "NO",
		ColumnDefault: &def,
		Extra:         "DEFAULT_GENERATED",
	}
	mysql57 := &FieldInfo{
		ColumnName:    "created_at",
		ColumnType:    "timestamp",
		DataType:      "timestamp",
		IsNullAble:    "NO",
		ColumnDefault: &def,
		Extra:         "",
	}
	if !mysql8.Equals(mysql57) {
		t.Errorf("expected MySQL 8 DEFAULT_GENERATED timestamp to equal MySQL 5.7 timestamp")
	}
}

func TestRenderReportMarkdownAndPath(t *testing.T) {
	oldMD := mdResultPath
	defer func() { mdResultPath = oldMD }()

	mdResultPath = "auto"
	p := resolveMarkdownReportPath(&Config{ConfigPath: "/tmp/zuzuche_ccc_db.json"})
	if !strings.HasSuffix(p, "mysql-schema-sync_zuzuche_ccc_db.md") {
		t.Errorf("unexpected auto markdown path: %s", p)
	}

	data := &ReportData{
		Meta: ReportMeta{
			Source:            "(dev:3306)/demo_db",
			Dest:              "(prod:6033)/demo_db",
			DestDB:            "demo_db",
			StartTime:         "2026-12-25 18:00:00",
			EndTime:           "2026-12-25 18:00:01",
			Duration:          "0.200 s",
			CheckedCount:      3,
			ChangedCount:      1,
			ChangedTableCount: 1,
			AlterCount:        1,
			UnchangedCount:    1,
			ExtraDestCount:    1,
		},
		CheckedTables: []CheckedTableItem{
			{Name: "t_ok", Status: "unchanged"},
			{Name: "t_change", Status: "changed"},
		},
		Tables: []ReportTableDiff{{
			Index:      1,
			Name:       "t_change",
			AlterType:  "alter",
			SyncStatus: "preview",
			SQLs:       []string{"ALTER TABLE `t_change` ADD `c` int NOT NULL DEFAULT 0;"},
			Tags:       []RiskTag{{Level: "warn", Label: "NULL → NOT NULL", Detail: "a|b 管道测试"}},
			DiffRows: []DiffRow{
				{Type: "equal", SourceText: "CREATE TABLE `t_change` ("},
				{Type: "add", SourceText: "  `c` int NOT NULL DEFAULT '0'"},
			},
		}},
		ExtraDestItems: []ExtraDestItem{{
			Table:   "t_legacy",
			Kind:    "table",
			Name:    "t_legacy",
			DropSQL: "DROP TABLE `t_legacy`;",
		}},
	}

	md := renderReportMarkdown(data)
	for _, want := range []string{
		"# MySQL Schema 差异报告：demo_db",
		"```sql",
		"ALTER TABLE `t_change` ADD `c` int NOT NULL DEFAULT 0;",
		"```diff",
		"+   `c` int NOT NULL DEFAULT '0'",
		"## 3. 目标库多出项",
		"`t_legacy`",
		"`t_ok`",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("markdown report missing expected content %q", want)
		}
	}
}

func TestFormatSummaryText(t *testing.T) {
	data := &ReportData{
		Meta: ReportMeta{
			Source:            "(dev:3306)/demo_db",
			Dest:              "(prod:6033)/demo_db",
			CheckedCount:      10,
			ChangedCount:      1,
			ChangedTableCount: 1,
			AlterCount:        1,
			UnchangedCount:    8,
			ExtraDestCount:    1,
			Duration:          "0.25 s",
		},
		Tables: []ReportTableDiff{{
			Name:        "route_tbl",
			AlterType:   "alter",
			CommentOnly: true,
			Tags:        []RiskTag{{Level: "info", Label: "仅注释变化"}},
		}},
		ExtraDestItems: []ExtraDestItem{{
			Table: "legacy_tbl",
			Kind:  "table",
			Name:  "legacy_tbl",
		}},
	}
	summary := formatSummaryText(data, "/tmp/a.html", "/tmp/a.md")
	for _, want := range []string{
		"Source: (dev:3306)/demo_db",
		"Dest:   (prod:6033)/demo_db",
		"checked=10 changed=1",
		"route_tbl [alter] tags=仅注释变化 (comment_only)",
		"legacy_tbl [table] legacy_tbl",
		"HTML: /tmp/a.html",
		"MD:   /tmp/a.md",
	} {
		if !strings.Contains(summary, want) {
			t.Errorf("summary missing %q:\n%s", want, summary)
		}
	}
}
