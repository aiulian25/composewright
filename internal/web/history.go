package web

import (
	"net/http"
	"strconv"

	"github.com/aiulian25/composewright/internal/store"
)

// historyQuery names the page of a version history, from 1.
const historyQuery = "history"

// pager moves through a list a page at a time.
type pager struct {
	Page  int
	Pages int
	Total int
	// Newer and Older are the links to the pages beside this one; empty
	// at an end.
	Newer string
	Older string
}

// historyPage is the page of the history a request asks for; 1 when it
// names none or no such number.
func historyPage(request *http.Request) int {
	page, err := strconv.Atoi(request.URL.Query().Get(historyQuery))
	if err != nil || page < 1 {
		return 1
	}
	return page
}

// historyOffset is how many versions come before a page.
func historyOffset(page int) int {
	return (max(page, 1) - 1) * store.HistoryPage
}

// historyPager pages through total versions listed at base.
func historyPager(base string, page, total int) pager {
	pages := max(1, (total+store.HistoryPage-1)/store.HistoryPage)
	shown := pager{Page: max(page, 1), Pages: pages, Total: total}
	link := func(number int) string {
		return base + "?" + historyQuery + "=" + strconv.Itoa(number) + "#history-title"
	}
	if shown.Page > 1 {
		shown.Newer = link(min(shown.Page-1, pages))
	}
	if shown.Page < pages {
		shown.Older = link(shown.Page + 1)
	}
	return shown
}
