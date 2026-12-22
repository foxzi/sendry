package template

import "strings"

// CampaignTestData is the data a campaign's email is rendered with in the
// wizard preview and in test sends: sample values for the variables src uses,
// the global variables, then the campaign variables on top; the unsubscribe
// link is "#".
func CampaignTestData(src string, globalVars map[string]string, campaignVars map[string]any) map[string]any {
	data := BuildSampleData(src)
	for k, v := range globalVars {
		data[k] = v
	}
	for k, v := range campaignVars {
		data[k] = v
	}
	data["unsubscribe_url"] = "#"
	return data
}

// AbsoluteURLs points the panel's own images (/uploads/ and /static/) of an
// email at its public origin, as an email read outside the panel needs.
func AbsoluteURLs(html, publicURL, publicUploadURL string) string {
	if publicURL == "" && publicUploadURL == "" {
		return html
	}
	uploadsBase := strings.TrimRight(publicUploadURL, "/")
	if uploadsBase == "" {
		uploadsBase = strings.TrimRight(publicURL, "/")
	}
	if uploadsBase != "" {
		html = strings.ReplaceAll(html, `src="/uploads/`, `src="`+uploadsBase+`/uploads/`)
	}
	staticBase := strings.TrimRight(publicURL, "/")
	if staticBase != "" {
		html = strings.ReplaceAll(html, `src="/static/`, `src="`+staticBase+`/static/`)
	}
	return html
}
