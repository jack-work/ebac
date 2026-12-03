package forge

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// fakeFiles is the "files" scenario of TestHelperProcess: GHE's pulls/<n>/files (#135). It returns the
// helper's exit status.
func fakeFiles(args []string) int {
	dir := os.Getenv("FAKE_FILES_DIR")
	total, _ := strconv.Atoi(os.Getenv("FAKE_FILES_TOTAL"))
	f, err := os.OpenFile(filepath.Join(dir, "calls.log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return 3
	}
	fmt.Fprintln(f, strings.Join(args, " "))
	f.Close()
	paginate, page := false, 1
	for _, a := range args {
		if a == "--paginate" {
			paginate = true
		}
		if m := regexp.MustCompile(`[?&]page=(\d+)`).FindStringSubmatch(a); m != nil {
			page, _ = strconv.Atoi(m[1])
		}
	}
	name := func(i int) string { return fmt.Sprintf("src/f%04d.go", i) }
	if paginate {
		if total > 100 {
			os.Stderr.WriteString("gh: Resource not accessible by personal access token (HTTP 403)\n")
			return 1
		}
		for i := 0; i < total; i++ {
			fmt.Println(name(i))
		}
		return 0
	}
	if p, times, ok := strings.Cut(os.Getenv("FAKE_FILES_FAIL"), ":"); ok && p == strconv.Itoa(page) {
		n, _ := strconv.Atoi(times)
		cf := filepath.Join(dir, "fail-"+p)
		b, _ := os.ReadFile(cf)
		done, _ := strconv.Atoi(strings.TrimSpace(string(b)))
		if done < n {
			os.WriteFile(cf, []byte(strconv.Itoa(done+1)), 0o600)
			os.Stderr.WriteString("gh: Forbidden (HTTP 403)\n")
			return 1
		}
	}
	for i := (page - 1) * 100; i < page*100 && i < total; i++ {
		fmt.Println(name(i))
	}
	return 0
}

// #135: PRFiles reads a pull request's files page by page (explicit &page=N on the repos/ path, never
// `gh api --paginate`, whose next link GHE answers 403), retries a page, and FAILS on a page it could not
// read: never a partial list (a > 100-file PR broke the author-watch path filter, 12-03).
func TestPRFilesReadsEveryPageByNumberAndNeverReturnsAPartialList(t *testing.T) {
	prFilesBackoff = 0 // no wall-clock sleep in a unit test
	pathOf := func(page int) string {
		return fmt.Sprintf("api repos/octo/widgets/pulls/7/files?per_page=100&page=%d --jq .[].filename", page)
	}
	cases := []struct {
		name      string
		total     int
		fail      string
		wantFiles int    // -1: an error, and no list
		wantErr   string // a substring of the named failure
		wantCalls []string
	}{
		{name: "250 files over 3 pages: all read by page number", total: 250, wantFiles: 250,
			wantCalls: []string{pathOf(1), pathOf(2), pathOf(3)}},
		{name: "exactly 100 files: page 2 is read and is empty", total: 100, wantFiles: 100,
			wantCalls: []string{pathOf(1), pathOf(2)}},
		{name: "1 file: one page", total: 1, wantFiles: 1, wantCalls: []string{pathOf(1)}},
		{name: "0 files: one empty page", total: 0, wantFiles: 0, wantCalls: []string{pathOf(1)}},
		{name: "a 403 once on page 2 is retried", total: 250, fail: "2:1", wantFiles: 250,
			wantCalls: []string{pathOf(1), pathOf(2), pathOf(2), pathOf(3)}},
		{name: "page 2 refused 3 times: a named failure, no partial list", total: 250, fail: "2:3", wantFiles: -1,
			wantErr:   "files of octo/widgets#7: page 2 unread after 3 tries",
			wantCalls: []string{pathOf(1), pathOf(2), pathOf(2), pathOf(2)}},
		{name: "more than 30 full pages: a named failure, no partial list", total: 3100, wantFiles: -1,
			wantErr: "files of octo/widgets#7: more than 30 pages of 100"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("FAKE_FILES_DIR", dir)
			t.Setenv("FAKE_FILES_TOTAL", strconv.Itoa(c.total))
			t.Setenv("FAKE_FILES_FAIL", c.fail)
			g := fakeGH(t, "files")
			files, err := g.PRFiles(context.Background(), "octo/widgets", 7)
			b, _ := os.ReadFile(filepath.Join(dir, "calls.log"))
			calls := strings.Split(strings.TrimSpace(string(b)), "\n")
			if c.wantFiles < 0 {
				if err == nil || !strings.Contains(err.Error(), c.wantErr) {
					t.Fatalf("err = %v, want one containing %q", err, c.wantErr)
				}
				if files != nil {
					t.Fatalf("a failed read returned %d file(s), want none (no partial list)", len(files))
				}
			} else {
				if err != nil {
					t.Fatalf("PRFiles: %v", err)
				}
				if len(files) != c.wantFiles {
					t.Fatalf("got %d files, want %d", len(files), c.wantFiles)
				}
				for i, f := range files {
					if want := fmt.Sprintf("src/f%04d.go", i); f != want {
						t.Fatalf("file %d = %q, want %q", i, f, want)
					}
				}
			}
			if c.wantCalls != nil && strings.Join(calls, "\n") != strings.Join(c.wantCalls, "\n") {
				t.Fatalf("gh calls:\n%s\nwant:\n%s", strings.Join(calls, "\n"), strings.Join(c.wantCalls, "\n"))
			}
			for _, call := range calls {
				if strings.Contains(call, "--paginate") {
					t.Fatalf("a call passed --paginate (GHE's next link is 403): %s", call)
				}
			}
		})
	}
}
