package internal

import (
	_ "embed"
	"encoding/json"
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
