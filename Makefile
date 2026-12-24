.PHONY: build install test check

# Builds bin/pr-review.
build:
	go build -o bin/pr-review ./cmd/pr-review

# Installs pr-review into GOBIN, or GOPATH/bin (~/go/bin) when it is not set.
install:
	go install ./cmd/pr-review

# Needs git; calls neither Claude nor GitHub.
test:
	go test -count=1 ./...

# go vet and the gofmt check.
check:
	go vet ./...
	@files="$$(gofmt -l .)"; if [ -n "$$files" ]; then echo "run gofmt -w on:"; echo "$$files"; exit 1; fi
