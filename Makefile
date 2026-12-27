.PHONY: build install test check fakes

# Builds bin/pr-review.
build:
	go build -o bin/pr-review ./cmd/pr-review

# Installs pr-review into GOBIN, or GOPATH/bin (~/go/bin) when it is not set.
install:
	go install ./cmd/pr-review

# Needs git; calls neither Claude nor GitHub. The review package takes several
# minutes, more on a CI runner; go test stops a package after 10 by default.
test:
	go test -count=1 -timeout 20m ./...

# go vet and the gofmt check.
check:
	go vet ./...
	@files="$$(gofmt -l .)"; if [ -n "$$files" ]; then echo "run gofmt -w on:"; echo "$$files"; exit 1; fi

# Runs a fake GitHub and a fake Claude, and builds bin/fakes/pr-review against
# them, to try the command by hand. What it prints says how, and how to end it.
# exec: Ctrl-C, or a SIGTERM to make, reaches the fakes, and they remove their folder.
fakes:
	@go test -c -o bin/fakes.test ./cmd/pr-review
	@PR_REVIEW_FAKES=bin/fakes exec bin/fakes.test -test.run='^TestFakes$$'
