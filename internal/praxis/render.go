package praxis

import (
	"fmt"
	"sort"
	"strings"
)

// Signature is how every comment of ours is signed.
const Signature = "John Kelliher's agents (figaro builder)"

// Title renders "[<topic>]", one "[k-n]" per ancestor piece (its path, root first), its own
// "[<k>-<n>]" and the summary: a child of piece [2-5] reads "[topic][2-5][1-3] ..." (#157).
func Title(i Issue) string {
	var b strings.Builder
	fmt.Fprintf(&b, "[%s]", strings.TrimSpace(i.Topic))
	for _, s := range i.Path {
		fmt.Fprintf(&b, "[%d-%d]", s.K, s.N)
	}
	fmt.Fprintf(&b, "[%d-%d] %s", i.K, ownN(i), strings.TrimSpace(i.Summary))
	return b.String()
}

func sortedChildren(i Issue) []Child {
	cs := append([]Child(nil), i.Children...)
	sort.SliceStable(cs, func(a, b int) bool { return cs[a].K < cs[b].K })
	return cs
}

// stackN is the n of i's children: an issue 0's n is its stack size; a split piece's own n is its
// parent's stack size, so its children count is its stack's (#170).
func stackN(i Issue) int {
	if i.K == 0 {
		return i.N
	}
	if i.PosN >= 1 && i.PosN != i.N {
		return i.N // a pre-rule split piece: its stored n is its children's stack (titlen-b)
	}
	return len(i.Children)
}

// stackPrefix is the whole path the children of i sit under: i's path, and i's own [k-n] when i is a
// piece (#170, as the children's titles render it).
func stackPrefix(i Issue) string {
	var b strings.Builder
	for _, st := range i.Path {
		fmt.Fprintf(&b, "[%d-%d]", st.K, st.N)
	}
	if i.K > 0 {
		fmt.Fprintf(&b, "[%d-%d]", i.K, ownN(i))
	}
	return b.String()
}

func childLine(i Issue, c Child) string {
	ref := "(not created yet)"
	if c.Number != 0 {
		ref = fmt.Sprintf("#%d", c.Number)
	}
	st := ""
	if c.Status != "" {
		st = " (" + string(c.Status) + ")"
	}
	sum := ""
	if c.Summary != "" {
		sum = " " + c.Summary
	}
	return fmt.Sprintf("- %s[%d-%d] %s%s%s", stackPrefix(i), c.K, stackN(i), ref, sum, st)
}

// Body renders the issue body: a child opens with "Part of #<parent>", "Stack: <k> of <n>",
// "Delivers: ..."; an issue 0 opens with "Delivers: ..." (after "Part of" when it sits under a
// child) and lists its children under "## Stack" in k order. A "## Contract" section follows when
// the form carries one, then one section per quality key the form carries (Repro, Evidence,
// Files, Verify, Must not break, Size, Risks, Load-bearing assumptions, Critical paths), and the
// praxis-id marker closes the body when the form has an id.
func Body(i Issue) string {
	var b strings.Builder
	if i.Parent != 0 {
		fmt.Fprintf(&b, "Part of #%d\n", i.Parent)
	}
	if i.K >= 1 {
		of := ownN(i) // its place in its issue 0, not its own children's range (titlen-b)
		fmt.Fprintf(&b, "Stack: %d of %d\n", i.K, of)
	}
	fmt.Fprintf(&b, "Delivers: %s\n", strings.TrimSpace(i.Delivers))
	if i.LiveChange != "" {
		fmt.Fprintf(&b, "Live change: %s\n", i.LiveChange)
	}
	if i.K == 0 || len(i.Children) > 0 { // #170: a split piece lists its stack too
		b.WriteString("\n## Stack\n")
		cs := sortedChildren(i)
		if len(cs) == 0 {
			fmt.Fprintf(&b, "%s, not split yet.\n", pieces(i.N))
		}
		for _, c := range cs {
			b.WriteString(childLine(i, c) + "\n")
		}
	}
	if c := strings.TrimSpace(i.Contract); c != "" {
		b.WriteString("\n## Contract\n" + c + "\n")
	}
	quality(&b, i)
	if i.ID != "" {
		b.WriteString("\n" + Marker(i.ID) + "\n")
	}
	return b.String()
}

// ClaimComment is posted once, when the issue is claimed.
func ClaimComment(i Issue) string {
	who := ""
	if i.Assignee != "" {
		who = fmt.Sprintf(" Assignee: @%s.", i.Assignee)
	}
	return fmt.Sprintf("Claimed by %s.%s", Signature, who)
}

// StatusComment is posted on each status change other than claim, split and done.
func StatusComment(i Issue) string {
	s := fmt.Sprintf("**Status:** %s", i.Status)
	if len(i.PRs) > 0 {
		s += " (" + prList(i.PRs) + ")"
	}
	return s + "\n\n" + Signature
}

// SplitComment is posted when the issue splits into its children; it lists them in k order.
func SplitComment(i Issue) string {
	var b strings.Builder
	fmt.Fprintf(&b, "**Status:** split into a stack of %s\n\n", pieces(stackN(i)))
	for _, c := range sortedChildren(i) {
		b.WriteString(childLine(i, c) + "\n")
	}
	b.WriteString("\n" + Signature)
	return b.String()
}

// DoneComment is posted when the issue is done, with its PRs (or, for an issue 0, its children).
func DoneComment(i Issue) string {
	var b strings.Builder
	b.WriteString("**Status:** done")
	if len(i.PRs) > 0 {
		b.WriteString(": fixed by " + prList(i.PRs))
	} else if len(i.Children) > 0 {
		b.WriteString(": every piece of the stack is done")
	}
	b.WriteString("\n\n" + Signature)
	return b.String()
}

func prList(prs []int) string {
	ps := make([]string, len(prs))
	for k, n := range prs {
		ps[k] = fmt.Sprintf("#%d", n)
	}
	return strings.Join(ps, ", ")
}

// Rendered is every text GitHub shows for an issue.
type Rendered struct {
	Title, Body, Comment string
}

// Render validates and renders an issue; Comment is the comment its current status posts.
func Render(i Issue, parent *ParentState) (Rendered, error) {
	if err := Validate(i, parent); err != nil {
		return Rendered{}, err
	}
	r := Rendered{Title: Title(i), Body: Body(i)}
	switch i.Status {
	case Claimed:
		r.Comment = ClaimComment(i)
	case Split:
		r.Comment = SplitComment(i)
	case Done:
		r.Comment = DoneComment(i)
	default:
		r.Comment = StatusComment(i)
	}
	return r, nil
}

func pieces(n int) string {
	if n == 1 {
		return "1 piece"
	}
	return fmt.Sprintf("%d pieces", n)
}

// RenderNew validates (ValidateNew) and renders an issue being created.
func RenderNew(i Issue, parent *ParentState) (Rendered, error) {
	if err := ValidateNew(i, parent); err != nil {
		return Rendered{}, err
	}
	return Render(i, parent)
}

// quality renders the optional quality keys (#94), each its own section, in the standard's order.
func quality(b *strings.Builder, i Issue) {
	sec := func(h string) { b.WriteString("\n## " + h + "\n") }
	list := func(h string, xs []string, code bool) {
		if nonEmpty(xs) == 0 {
			return
		}
		sec(h)
		for _, x := range xs {
			if x = strings.TrimSpace(x); x == "" {
				continue
			}
			if code && !strings.Contains(x, "`") {
				x = "`" + x + "`"
			}
			b.WriteString("- " + x + "\n")
		}
	}
	if r := strings.TrimSpace(i.Repro); r != "" {
		sec("Repro")
		b.WriteString(r + "\n")
	}
	if e := i.Evidence; e != nil && strings.TrimSpace(e.Query+e.Window+e.Counts) != "" {
		sec("Evidence")
		if q := strings.TrimSpace(e.Query); q != "" {
			f := fence(q)
			b.WriteString("Query:\n" + f + "\n" + q + "\n" + f + "\n")
		}
		if w := strings.TrimSpace(e.Window); w != "" {
			b.WriteString("Window: " + w + "\n")
		}
		if c := strings.TrimSpace(e.Counts); c != "" {
			b.WriteString("Counts: " + c + "\n")
		}
	}
	if w := strings.TrimSpace(i.Why); w != "" {
		sec("Why this piece exists")
		b.WriteString(w + "\n")
	}
	if a := strings.TrimSpace(i.Approach); a != "" {
		sec("Approach")
		b.WriteString(a + "\n")
	}
	list("Files", i.Files, true)
	list("Needs", i.Needs, false)
	if nonEmpty(i.Verify) > 0 || strings.TrimSpace(i.Mutation) != "" {
		sec("Verify")
		if nonEmpty(i.Verify) > 0 {
			f := fence(strings.Join(i.Verify, "\n"))
			b.WriteString(f + "\n")
			for _, v := range i.Verify {
				if v = strings.TrimSpace(v); v != "" {
					b.WriteString(v + "\n")
				}
			}
			b.WriteString(f + "\n")
		}
		if m := strings.TrimSpace(i.Mutation); m != "" {
			b.WriteString("Red mutation: " + m + "\n")
		}
	}
	list("Must not break", i.MustNotBreak, false)
	if s := strings.TrimSpace(i.Size); s != "" {
		sec("Size")
		b.WriteString(s + "\n")
	}
	list("Risks", i.Risks, false)
	if len(i.Assumptions) > 0 {
		sec("Load-bearing assumptions")
		b.WriteString("| Assumption | Proof | Ref |\n|---|---|---|\n")
		for _, a := range i.Assumptions {
			fmt.Fprintf(b, "| %s | %s | %s |\n", cell(a.Text), cell(string(a.Proof)), cell(a.Ref))
		}
	}
	if len(i.CriticalPaths) > 0 {
		sec("Critical paths")
		b.WriteString("| Path | What changes | Evidence |\n|---|---|---|\n")
		for _, c := range i.CriticalPaths {
			fmt.Fprintf(b, "| %s | %s | %s |\n", cell(c.Path), cell(c.Change), cell(c.Evidence))
		}
	}
}

// fence is a code fence longer than any backtick run in text, so the text cannot close it.
func fence(text string) string {
	longest, run := 0, 0
	for _, r := range text {
		if r == '`' {
			run++
			if run > longest {
				longest = run
			}
		} else {
			run = 0
		}
	}
	return strings.Repeat("`", max(3, longest+1))
}

// cell makes text safe for one Markdown table cell.
func cell(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	return strings.ReplaceAll(s, "|", "\\|")
}
