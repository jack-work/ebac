package poll

import (
	"fmt"
	"strings"
	"time"

	"github.com/jack-work/ebac/sdk/model"
	"github.com/jack-work/figaro/api/rpc"
)

// seatFields are the fields of a post its writer sets; every other one is a
// receipt of ebac's, and a change of it does not make the post new.
var seatFields = map[string]bool{"pr": true, "body": true, "reply_to": true, "path": true, "line": true, "event": true,
	"resolve": true, "react": true, "rev": true, "by_aria": true, "by_role": true, "by_role_form": true}

// writtenPosts are the posts a seat wrote since the watermark. A patch that
// writes the whole post key does not show which post changed and proves none
// new; without a delta nothing is proven.
func writtenPosts(since *rpc.FormResponse) map[string]bool {
	written := map[string]bool{}
	if !since.Delta {
		return written
	}
	for _, vp := range since.Patches {
		if o := vp.Patch.Object; o == nil {
			continue
		} else if _, whole := o.Set["post"]; whole {
			continue
		}
		for _, e := range vp.Patch.Entries() {
			rest, ok := strings.CutPrefix(e.Key, "post.")
			if !ok || e.New == nil {
				continue
			}
			if id, field, _ := strings.Cut(rest, "."); seatFields[field] {
				written[id] = true
			}
		}
	}
	return written
}

// outboxAge decides which posts are young enough to be sent by themselves:
// written since the last look at the outbox, since is when that was.
type outboxAge struct {
	written map[string]bool
	since   time.Time
	now     time.Time
	dated   map[string]time.Time
}

// hold says why a post is not sent by itself ("": it may be). A known age
// decides alone. A post with none goes only when it was written since a look at
// the outbox that is itself young; that look bounds its age, and is kept in
// dated, for the receipt to write as the post's at.
func (a *outboxAge) hold(id string, p *model.Post) string {
	why := a.tooOld(id, p)
	if why == "" {
		p.Held, p.HeldAt = "", ""
	}
	return why
}

func (a *outboxAge) tooOld(id string, p *model.Post) string {
	if at, known := model.PostQueuedAt(id, p, a.now); known {
		if a.now.Sub(at) <= model.PostLife {
			return ""
		}
		return fmt.Sprintf("it waited too long: queued %s, more than %s ago", at.UTC().Format(time.RFC3339), model.PostLife)
	}
	if look := a.now.Sub(a.since); a.written[id] && look >= 0 && look <= model.PostLife {
		if a.dated == nil {
			a.dated = map[string]time.Time{}
		}
		a.dated[id] = a.since
		return ""
	}
	return "ebac does not know when it was written, so it may be old"
}

// holdPost leaves a post unsent, with the command that sends it after all: it
// makes the same post young, so its marker still stops a second send. One whose
// marker is on its pull request did go out: it is told as sent.
func holdPost(w *model.Critic, snap *model.Snapshot, me, id string, p *model.Post, why string, now time.Time) {
	if p.HasBody() && p.Sent == nil && snap != nil && snap.PRs[model.PRKey(p.PR)] != nil {
		if url, landed := model.FindMarker(snap.PRs[model.PRKey(p.PR)], me, model.PostMarker(w.Name, id)); landed {
			p.Sent, p.Error = &model.PostReceipt{URL: url, At: now.Format(time.RFC3339), Recovered: true}, ""
		}
	}
	if p.Terminal() {
		p.Held, p.HeldAt = "", ""
		return
	}
	p.Held = why + fmt.Sprintf(`. ebac does not send it by itself; look whether it is there already, then to send it: figaro set --id %s post.%s.at "$(date -u +%%FT%%TZ)"`, w.FormID, id)
	if p.HeldAt == "" {
		p.HeldAt = now.Format(time.RFC3339)
	}
}
