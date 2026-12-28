package handlers

import (
	"net/http"
	"net/url"
	"strconv"
)

// listPageSize is the number of rows on a page of the lists cut by listPage.
const listPageSize = 25

// listPage cuts the page asked for in ?page= out of a list loaded as a whole
// and puts the numbers of the "list_pager" template into data. A page past the
// end, e.g. after deleting its last row, is the last one.
func listPage[T any](r *http.Request, data map[string]any, items []T) []T {
	total := len(items)
	totalPages := max((total+listPageSize-1)/listPageSize, 1)
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	page = min(max(page, 1), totalPages)
	start := (page - 1) * listPageSize

	// the links keep the search and the filters of the list
	link := func(page int) string {
		q := r.URL.Query()
		q.Set("page", strconv.Itoa(page))
		return (&url.URL{Path: r.URL.Path, RawQuery: q.Encode(), Fragment: "results"}).String()
	}
	data["PrevURL"] = link(page - 1)
	data["NextURL"] = link(page + 1)
	data["Total"] = total
	data["Page"] = page
	data["TotalPages"] = totalPages
	return items[start:min(start+listPageSize, total)]
}
