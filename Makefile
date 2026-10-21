.PHONY: test build bench vet liqbot doctor research research-quick proofs

test:
	go test ./... -count=1

vet:
	gofmt -l . && go vet ./...

build:
	go build -ldflags "-X main.version=$$(git describe --always --dirty 2>/dev/null || echo dev)" -o bin/mevsim ./cmd/mevsim

bench:
	go test ./internal/... -bench=. -run=^$$ -benchmem

liqbot:
	go build -o bin/liqbot ./cmd/liqbot

doctor: liqbot
	./bin/liqbot doctor

# research: one command, one log file (results/_runs/) to attach in chat
research:
	./tools/research_all.sh full

research-quick:
	./tools/research_all.sh quick

# the open Week 2-4 proofs (~1 h 20 m): one log in results/_runs/ to attach
proofs:
	./tools/research_all.sh proofs
