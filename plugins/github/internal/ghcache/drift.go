package ghcache

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/jack-work/ebac/sdk/plugin"
	"github.com/jack-work/ebac/sdk/prbody"
)

// Template drift. Once a day per schema repo the cache reads the blob sha of
// the repo's PR template on its default branch (one REST call). Every render
// passes it to sdk/prbody as the main template: a new blob refuses every
// render (the PR's write-refused.prbody-template alarm; nothing is written)
// and the register carries ONE sync.alarm.template-drift.<repo> until the
// schema is cut from the new template. A read that fails keeps the last sha
// and is tried again the next round.

// DriftEvery is how often the template's blob is read.
const DriftEvery = 24 * time.Hour

// AlarmTemplateDrift is the register's alarm kind for a moved template.
const AlarmTemplateDrift = "template-drift"

// Drift is one repo's template blob as last read.
type Drift struct {
	SHA string    `json:"sha"`
	At  time.Time `json:"at"`
}

// templateBlob reads a file's blob sha on the default branch (REST).
type templateBlob interface {
	TemplateBlob(ctx context.Context, repo, path string) (string, error)
}

// driftCheck reads the due templates (not on a write-only round).
func (s *syncer) driftCheck(st *State, wakeOnly bool) {
	if wakeOnly || len(s.p.Schemas) == 0 {
		return
	}
	tb, ok := s.gh.(templateBlob)
	if !ok {
		return
	}
	for _, repo := range sortedKeys(s.p.Schemas) {
		sc := s.schemaFor(repo)
		if sc == nil {
			continue
		}
		if d := st.Drift[repo]; d != nil && s.now.Sub(d.At) < DriftEvery {
			continue
		}
		sha, err := tb.TemplateBlob(s.ctx, repo, sc.TemplatePath)
		if err != nil || sha == "" {
			s.logf("prbody: the %s template's blob could not be read (%v): the last read stands, tried again next round", repo, err)
			continue
		}
		if st.Drift == nil {
			st.Drift = map[string]*Drift{}
		}
		st.Drift[repo] = &Drift{SHA: sha, At: s.now}
		s.logf("prbody: the %s template is blob %s (schema %s)", repo, sha, sc.TemplateSHA)
	}
}

// mainSHA is repo's template blob as last read ("" = not read yet).
func (s *syncer) mainSHA(repo string) string {
	if s.drift == nil {
		return ""
	}
	if d := s.drift[repo]; d != nil {
		return d.SHA
	}
	return ""
}

// driftAlarms raises the register's drift alarm for each repo whose template
// moved past its schema.
func (c *creator) driftAlarms() {
	for _, repo := range sortedKeys(c.p.Schemas) {
		sc := c.s.schemaFor(repo)
		main := c.s.mainSHA(repo)
		if sc == nil || main == "" || main == sc.TemplateSHA {
			continue
		}
		c.regAlarm(AlarmTemplateDrift, repo, map[string]any{"schema_sha": sc.TemplateSHA, "main_sha": main,
			"detail": "the PR template moved on the default branch: no body is rendered until the schema is cut from the new template"})
	}
}

// The one-shot import. ours.prbody_import.<id> = {repo} reads the body of
// each tracked OPEN pull request of ours in repo that is NOT enrolled and has
// no body slots on its form into its form (strict, else loose), and lists
// what the schema still refuses on the form's prbody_import key, for its
// seat. Nothing is enrolled and nothing is written to GitHub: a seat fills
// the slots and sets prbody.enrolled, and the renderer takes over. Each
// request runs once (MaxImportPerRound PRs a round until none is left).

// MaxImportPerRound bounds a round's imports (one small read each).
const MaxImportPerRound = 20

// Import is one import request's bookkeeping (State.Imports, by id).
type Import struct {
	Repo     string         `json:"repo"`
	Done     bool           `json:"done,omitempty"`
	PRs      int            `json:"prs"`
	Complete int            `json:"complete"`
	Missing  map[string]int `json:"missing,omitempty"` // "#<n>" -> slots missing
	At       time.Time      `json:"at"`
}

// imports runs the import requests; it returns the form writes.
func (c *creator) imports(asks map[string]json.RawMessage, ents map[string]*Entity, forms map[string]*formView) []plugin.FormWrite {
	var out []plugin.FormWrite
	if c.st.Imports == nil {
		c.st.Imports = map[string]*Import{}
	}
	for _, id := range unionKeys(asks, c.st.Imports) {
		raw, asked := asks[id]
		im := c.st.Imports[id]
		if !asked {
			delete(c.st.Imports, id)
			continue
		}
		if im == nil {
			var a struct {
				Repo string `json:"repo"`
			}
			if json.Unmarshal(raw, &a) != nil || a.Repo == "" {
				c.regAlarm(AlarmUnparseable, "prbody_import-"+id, map[string]any{"detail": "ours.prbody_import.<id> = {repo}"})
				continue
			}
			im = &Import{Repo: a.Repo, At: c.p.Now.UTC()}
			c.st.Imports[id] = im
		}
		if !im.Done {
			out = append(out, c.importSome(id, im, ents, forms)...)
		}
		c.regSet("prbody_import", id, map[string]any{"repo": im.Repo, "done": im.Done, "prs": im.PRs, "complete": im.Complete, "missing": im.Missing})
	}
	return out
}

func (c *creator) importSome(id string, im *Import, ents map[string]*Entity, forms map[string]*formView) []plugin.FormWrite {
	sc := c.s.schemaFor(im.Repo)
	if sc == nil {
		c.regAlarm("scope", "prbody_import-"+id, map[string]any{"detail": "no PR body schema for " + im.Repo})
		im.Done = true
		return nil
	}
	ours := strings.ToLower(c.p.Ours)
	var todo []string
	for k, e := range ents {
		fv := forms[k]
		if e.Repo != im.Repo || e.Kind == KindIssue || e.State != "OPEN" || e.PB != nil || e.Imported || fv == nil || fv.gh == nil {
			continue
		}
		if ours == "" || strings.ToLower(fv.gh.Author) != ours || len(fv.bodyRaw) > 0 || (fv.enrolled != nil && *fv.enrolled) {
			continue
		}
		todo = append(todo, k)
	}
	sort.Strings(todo)
	var out []plugin.FormWrite
	for i, k := range todo {
		if i >= MaxImportPerRound {
			return out // the rest next round
		}
		e := ents[k]
		fr, err := c.s.readPR(e.Repo, e.N)
		if err != nil {
			c.s.logf("prbody import %s: %s: read failed: %v (next round)", id, k, err)
			return out
		}
		p := prbody.Parse(sc, fr.Body)
		var missing []string
		for _, a := range p.Ambiguous {
			missing = append(missing, fmt.Sprintf("%s: ambiguous: %s", a.Key, a.Why))
		}
		_, refs := sc.Check(prbody.Input{Values: p.Values, ChangedPaths: fr.Paths, Author: fr.Author, PR: e.N})
		for _, r := range refs {
			missing = append(missing, r.String())
		}
		if fr.More {
			missing = append(missing, fmt.Sprintf("more than %d changed files: the sections they decide were not judged", MaxPRFiles))
		}
		e.Imported = true
		im.PRs++
		if len(missing) == 0 {
			im.Complete++
		} else {
			if im.Missing == nil {
				im.Missing = map[string]int{}
			}
			im.Missing[fmt.Sprintf("#%d", e.N)] = len(missing)
		}
		out = append(out, plugin.FormWrite{Key: k, Set: map[string]json.RawMessage{
			"body":          mustJSON(p.Values),
			"prbody_import": mustJSON(map[string]any{"missing": missing, "at": c.p.Now.UTC().Format(time.RFC3339), "request": id}),
		}, ExpectAbsent: []string{"body"}})
	}
	im.Done = true
	return out
}
