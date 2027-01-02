package keyfactor

import (
	"context"
	"fmt"
	"net/http"

	"github.com/hashicorp/terraform-plugin-log/tflog"
)

// lookupPageSize is the ReturnLimit requested on each page of a list that is searched by name. Command
// answers a list request that carries no paging parameters with its default first page of 50, so a name
// lookup that reads one response sees only the first 50 items and reports every later one as not found.
// 100 is the page size keyfactor-go-client's GetTemplates already uses against Command.
const lookupPageSize int32 = 100

// lookupMaxPages bounds findInPagedList. It is a safety stop against a server that does not honor the page
// parameter, not a limit a real instance is expected to reach (1000 pages of lookupPageSize is 100000
// items). It is a variable so a test can lower it instead of serving thousands of pages.
var lookupMaxPages = 1000

// findInPagedList searches a Command list endpoint that cannot filter by name server-side, one page at a
// time, and returns the first item for which match is true. list requests one page (1-based, as Command's
// PageReturned is) of pageSize items. idOf names an item (an integer ID, or a GUID string for agents); it is
// used only to notice a server that ignores PageReturned and sends the same page again.
//
// Items are matched in the order Command lists them, page after page, so the result is the same item a
// search of the complete list would return first, and the search stops at it without reading the rest.
// The search ends without a match at the first page that holds fewer than pageSize items, the last page.
// It fails, instead of reporting "not found", when the answer cannot be known: a request failed, a page
// repeated the first item of the page before it, or lookupMaxPages pages were read without reaching the
// end. errResp is the *http.Response of the failed request, for the caller to put its body in the error
// it reports; it is nil in every other case.
//
// what names the list in log lines and errors, for example "certificate templates".
func findInPagedList[T any, ID comparable](
	ctx context.Context,
	what string,
	list func(page, pageSize int32) ([]T, *http.Response, error),
	idOf func(T) ID,
	match func(T) bool,
) (found T, ok bool, errResp *http.Response, err error) {
	var prevFirstID ID
	for page := 1; page <= lookupMaxPages; page++ {
		items, resp, listErr := list(int32(page), lookupPageSize)
		if listErr != nil {
			return found, false, resp, listErr
		}
		tflog.Debug(ctx, fmt.Sprintf("Searched page %d of %s: %d item(s)", page, what, len(items)))

		for _, item := range items {
			if match(item) {
				return item, true, nil, nil
			}
		}

		if int32(len(items)) < lookupPageSize {
			// A short (or empty) page is the last one.
			return found, false, nil, nil
		}

		firstID := idOf(items[0])
		if page > 1 && firstID == prevFirstID {
			return found, false, nil, fmt.Errorf(
				"page %d of %s starts with the same item (id %v) as page %d, so Command is ignoring the PageReturned "+
					"parameter and the full list cannot be searched",
				page, what, firstID, page-1)
		}
		prevFirstID = firstID
	}

	return found, false, nil, fmt.Errorf(
		"%s were not exhausted after %d pages of %d, so the full list cannot be searched",
		what, lookupMaxPages, lookupPageSize)
}

// listAllInPagedList reads every page of a Command list endpoint and returns all the items, in the order
// Command lists them, page after page. It reads the pages as findInPagedList does, with no item matching:
// it ends at the first page that holds fewer than pageSize items, an empty page included, and it fails in
// every case findInPagedList fails (a request failed, a page repeated the first item of the page before it,
// or lookupMaxPages pages did not reach the end). On failure it returns no items, never a partial list;
// errResp is as for findInPagedList.
func listAllInPagedList[T any, ID comparable](
	ctx context.Context,
	what string,
	list func(page, pageSize int32) ([]T, *http.Response, error),
	idOf func(T) ID,
) (all []T, errResp *http.Response, err error) {
	_, _, errResp, err = findInPagedList(ctx, what, list, idOf, func(item T) bool {
		all = append(all, item)
		return false
	})
	if err != nil {
		return nil, errResp, err
	}
	return all, nil, nil
}
