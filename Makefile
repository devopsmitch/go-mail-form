APP_NAME := go-mail-form
PORT ?= 3000
GOVULNCHECK := golang.org/x/vuln/cmd/govulncheck@v1.11.0

.PHONY: build run clean docker test vuln

build:
	CGO_ENABLED=0 go build -o $(APP_NAME) .

test:
	go test -race ./...

vuln:
	go run $(GOVULNCHECK) ./...

run: build
	PORT=$(PORT) ./$(APP_NAME)

clean:
	rm -f $(APP_NAME)

docker:
	docker build -t $(APP_NAME) .
