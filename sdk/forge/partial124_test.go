package forge

import (
	"context"
	"strings"
	"testing"
)

// #124 incident replay: gh exits 1 on an aliased read whose reply names one
// alias it could not resolve, after printing that reply. The read keeps the
// aliases GitHub answered and returns the error on its path. RED before: the
// whole read failed with gh's message and no data.
func TestAReplyWithAliasErrorsIsAnAnswerThoughGhExitsOne(t *testing.T) {
	data, errs, err := fakeGH(t, "partial-exit1").GraphQLPartial(context.Background(), "query{ r0: repository(owner:\"o\",name:\"r\"){ p1: pullRequest(number:1){number} i952600: issue(number:952600){number} } }")
	if err != nil {
		t.Fatalf("the read failed: %v", err)
	}
	if string(data) != `{"r0":{"p1":{"number":1},"i952600":null}}` {
		t.Fatalf("data %s", data)
	}
	if len(errs) != 1 || errs[0].Type != "NOT_FOUND" || len(errs[0].Path) != 2 || errs[0].Path[1] != "i952600" {
		t.Fatalf("errors %+v, want one NOT_FOUND at r0.i952600", errs)
	}
}

// A refused call (data null beside the error) stays a failure though gh
// printed a reply: nothing was answered.
func TestARefusedCallIsAFailureThoughGhPrintedAReply(t *testing.T) {
	_, _, err := fakeGH(t, "refused-exit1").GraphQLPartial(context.Background(), "query{ viewer{login} }")
	if err == nil || !strings.HasPrefix(err.Error(), "gh api graphql -f query=") || !strings.HasSuffix(err.Error(), ": gh: API rate limit exceeded") {
		t.Fatalf("err %v, want gh's failure", err)
	}
}
