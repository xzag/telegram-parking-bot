APP_NAME := parking-bot

GOOS ?= linux
GOARCH ?= amd64
BUILD = CGO_ENABLED=0 GOOS=$(GOOS) GOARCH=$(GOARCH) go build -trimpath -buildvcs=false -ldflags="-s -w"
ARCHIVE = $(APP_NAME)-$(GOOS)-$(GOARCH).tar.gz
RELEASE_FILES := LICENSE README.MD MIGRATION.md scripts/deploy.sh packaging/parking-bot.service packaging/parking.env.example

.PHONY: build run tidy test check clean deploy install restart logs status package release
build:
	$(BUILD) -o $(APP_NAME) ./cmd/bot

run:
	go run ./cmd/bot

tidy:
	go mod tidy

test:
	go test ./...

check:
	go mod verify
	go vet ./...
	go test -race ./...
	bash -n scripts/deploy.sh
	bash -n scripts/check-release.sh

clean:
	rm -f $(APP_NAME) dist/linux-*/$(APP_NAME) dist/$(APP_NAME)-linux-*.tar.gz dist/$(APP_NAME)-linux-*.tar.gz.sha256

deploy: package
	@test -n "$(SERVER)" || { echo "Set SERVER to the SSH destination"; exit 1; }
	scp dist/$(ARCHIVE) dist/$(ARCHIVE).sha256 "$(SERVER):"

install: build
	sudo ./scripts/deploy.sh install

restart:
	sudo systemctl restart parking-bot

logs:
	journalctl -u parking-bot -f

status:
	systemctl status parking-bot

package:
	mkdir -p dist/$(GOOS)-$(GOARCH)
	$(BUILD) -o dist/$(GOOS)-$(GOARCH)/$(APP_NAME) ./cmd/bot
	tar --owner=0 --group=0 --numeric-owner --mode='u+rwX,go+rX,go-w' --mtime=@0 -czf dist/$(ARCHIVE) $(RELEASE_FILES) -C dist/$(GOOS)-$(GOARCH) $(APP_NAME)
	cd dist && sha256sum $(ARCHIVE) > $(ARCHIVE).sha256
	./scripts/check-release.sh $(ARCHIVE)

release:
	$(MAKE) package GOOS=linux GOARCH=amd64
	$(MAKE) package GOOS=linux GOARCH=arm64
