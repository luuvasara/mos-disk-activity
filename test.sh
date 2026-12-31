#!/bin/sh
# Runs the checks and tests in containers:  ./test.sh
# The last part needs a privileged container (file access events and mergerfs).
# BUILD_HOST=user@host runs it there over SSH; BUILD_WRAP goes before docker, ex. "flock -w 3600 /tmp/build.lock".
set -eu
cd "$(dirname "$0")"
golang=golang:1.27-bookworm@sha256:d545147393d9f53226bb60624f0f53a6173493c9d3eb456ec800e15b9152036e
node=node:22-bookworm-slim@sha256:c88745c2d38bc82ba20d2bdfdb18423b1d2b8968dbcfc6dbae140044ed14b31e
debian=debian:trixie-slim
limits="--memory=1500m --memory-swap=1500m"
on() { # a command, here or on the build host
	if [ -n "${BUILD_HOST:-}" ]; then ssh "$BUILD_HOST" "${BUILD_WRAP:-} $1"; else sh -c "${BUILD_WRAP:-} $1"; fi
}

# Each archive is made first: in a pipe a failed tar would go unnoticed.
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

# no settings.json in the repository: the defaults are in the program, and a file here could replace saved settings
root=
[ ! -f settings.json ] || root=settings.json
tar -cf "$tmp/src.tar" go.mod release_test.go page/plugin.config.js page/vite.config.js $root main.go main_test.go saved.go internal functions maintainer.json plugins test build.sh test.sh
on "docker run --rm -i $limits $golang sh -euc 'mkdir /w; cd /w; tar x
		apt-get update -qq >&2; apt-get install -qq -y --no-install-recommends jq shellcheck >&2
		gofmt -d . >&2
		test -z \"\$(gofmt -l .)\"
		go vet ./...
		GOARCH=arm64 go vet ./...
		shellcheck -S warning functions build.sh test.sh test/live.sh
		for f in maintainer.json plugins/*.json; do jq -e . \$f >/dev/null; done
		go test -p 2 -count=1 -v ./...'" <"$tmp/src.tar"

# The real kernel and mergerfs.
tar -cf "$tmp/live-src.tar" go.mod main.go saved.go internal test/live.sh
on "docker run --rm -i $limits $golang sh -euc 'mkdir /w; cd /w; tar x; CGO_ENABLED=0 go build -p 2 -o mos-disk-activity . >&2; tar c mos-disk-activity test/live.sh'" <"$tmp/live-src.tar" >"$tmp/live.tar"
on "docker run --rm -i --privileged $limits $debian sh -euc 'mkdir /w; cd /w; tar x; sh test/live.sh /w/mos-disk-activity'" <"$tmp/live.tar"

# The page's own logic.
tar -cf "$tmp/page.tar" page/package.json page/src page/test
on "docker run --rm -i $limits $node sh -euc 'mkdir /w; cd /w; tar x; node --test page/test/*.test.js'" <"$tmp/page.tar"
