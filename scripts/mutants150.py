#!/usr/bin/env python3
"""#150 r2 mutants: each applies ONE change to the green tree (cwd) and names the row that must go red.
usage: mutants150.py NAME   (apply)   |   mutants150.py --list"""
import sys

M = {
    "M-B1a-premint-save-ends-refusal": ("internal/form/formstate.go",
        "	return s.saveRound(ctx, w, snap, receipts, fresh, false)\n",
        "	return s.saveRound(ctx, w, snap, receipts, fresh, true)\n",
        "./internal/form/", "TestOnlyThePostMintSaveEndsARefusal"),
    "M-B1b-remark-zeroes-alarm": ("internal/form/runtime_local.go",
        "		r.Children[k] = id\n	}\n	s.hold(formID, r)\n",
        "		r.Children[k] = id\n	}\n	r.AlarmedAt = time.Time{}\n	s.hold(formID, r)\n",
        "./internal/form/", "TestStateRefusedMarker"),
    "M-B2a-alarm-on-any-refused-error": ("internal/poll/poll.go",
        "func (p *Poller) endRound(ctx context.Context, w *model.Critic, _ error) {\n	if r, refused := p.Store.StateRefused(w.FormID); refused {",
        "func (p *Poller) endRound(ctx context.Context, w *model.Critic, err error) {\n	if r, _ := p.Store.StateRefused(w.FormID); form.Refused(err) {",
        "./internal/poll/", "TestTheAlarmIsTheCriticsOwnRefusal"),
    "M-B2b-no-alarm-on-the-failed-plugin-path": ("internal/poll/poll.go",
        "func (p *Poller) endRound(ctx context.Context, w *model.Critic, _ error) {\n	if r, refused := p.Store.StateRefused(w.FormID); refused {",
        "func (p *Poller) endRound(ctx context.Context, w *model.Critic, err error) {\n	if r, refused := p.Store.StateRefused(w.FormID); refused && form.Refused(err) {",
        "./internal/poll/", "TestTheAlarmIsTheCriticsOwnRefusal"),
    "M-B3a-failed-mark-not-held": ("internal/form/runtime_local.go",
        "		r.Children[k] = id\n	}\n	s.hold(formID, r)\n",
        "		r.Children[k] = id\n	}\n",
        "./internal/form/", "TestStateRefusedFailsClosed"),
    "M-B3b-stat-error-reads-absent": ("internal/form/runtime_local.go",
        "err != nil && errors.Is(err, fs.ErrNotExist) {",
        "err != nil {",
        "./internal/form/", "TestStateRefusedFailsClosed"),
    "M-B1c-recorded-child-not-reused": ("internal/poll/forms.go",
        "if rec := p.Store.RecordedChild(w.FormID, fw.Key); rec != \"\" {",
        "if rec := p.Store.RecordedChild(w.FormID, fw.Key); rec != \"\" && false {",
        "./internal/poll/", "TestThreeRoundsMintTheLostChildrenOnce"),
    "M-B1d-landed-save-drops-recorded-children": ("internal/form/formstate.go",
        "			adoptRecorded(w, r.Children)\n",
        "			_ = r\n",
        "./internal/poll/", "TestThreeRoundsMintTheLostChildrenOnce"),
    "M-N2-archived-recorded-child-pins-the-refusal": ("internal/form/runtime_local.go",
        "		if _, archived := w.Runtime.ArchivedChildren[k]; archived {\n			continue\n		}\n		return false",
        "		return false",
        "./internal/poll/", "TestAnArchivedRecordedChildDoesNotPinTheRefusal"),
    "M-d-mint-gate-off": ("internal/poll/forms.go",
        "if r, refused := p.Store.StateRefused(w.FormID); refused {",
        "if r, refused := p.Store.StateRefused(w.FormID); refused && false {",
        "./internal/poll/", "TestARefusedStateWriteMintsNothingNextRound"),
    "M-a-keel-state-kept-on-the-form": ("internal/form/runtime_local.go",
        'var localRuntime = []string{"scout", "keel_branches"}',
        'var localRuntime = []string{"scout"}',
        "./internal/form/", "TestEightySixBranchesFitOnlyOffTheForm"),
}

if sys.argv[1] == "--list":
    for k, v in M.items():
        print(k, v[3], v[4])
    sys.exit(0)
path, a, b, _, _ = M[sys.argv[1]]
s = open(path).read()
if a not in s:
    sys.exit(f"NOT-APPLIED {sys.argv[1]}: anchor missing in {path}")
open(path, "w").write(s.replace(a, b, 1))
