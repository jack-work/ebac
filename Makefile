# ebac: the binary is cmd/ebac; nothing is built into the repo root.
.PHONY: build vet test live mutants mutants-check

build:
	go build -o bin/ebac ./cmd/ebac

vet:
	go vet ./...

test: vet
	go test ./...

# Talks to the real figaro daemon: mints and removes throwaway forms.
# TestLiveRoleSendReachesTheHolder spends a real aria turn, so it is skipped here.
live:
	EBAC_LIVE=1 go test -count=1 -run TestLive -skip TestLiveRoleSendReachesTheHolder ./...

# Static: every mutant row's old text applies exactly once and its test exists. The flake check runs the same.
mutants-check:
	python3 scripts/mutate.py --check scripts/mutants-*.tsv

# Runs every mutant against its tests: about a thousand go test pairs, hours of CPU.
mutants:
	@rc=0; for f in scripts/mutants-*.tsv; do echo "== $$f"; python3 scripts/mutate.py $$f || rc=1; done; exit $$rc
