#!/bin/sh
# Collects the licenses of the Go toolchain and the third-party modules compiled into the mercure binary.
set -eu

out=${1:-THIRD_PARTY_LICENSES.md}
case $out in /*) ;; *) out=$(pwd)/$out ;; esac
tags=deprecated_transport,deprecated_topic,deprecated_claim,nobadger,nomysql,nopgx

cd "$(dirname "$0")/caddy"

modules=$(
	for goos in linux darwin windows; do
		GOOS=$goos go list -deps -tags "$tags" \
			-f '{{with .Module}}{{if not .Main}}{{with .Replace}}{{.Path}} {{.Version}} {{.Dir}}{{else}}{{.Path}} {{.Version}} {{.Dir}}{{end}}{{end}}{{end}}' \
			./mercure
	done | sort -u
)

{
	printf '# Third-party licenses\n\nLicenses of the software compiled into the mercure binary.\n'
	printf '\n## Go %s\n\n```text\n' "$(go env GOVERSION)"
	goroot=$(go env GOROOT)
	# Some distributions, such as Homebrew, move the license out of GOROOT.
	cat "$goroot/LICENSE" 2>/dev/null || cat "$goroot/../LICENSE"
	printf '```\n'

	echo "$modules" | while read -r path version dir; do
		case $path in github.com/dunglas/mercure | github.com/dunglas/mercure/* | ../* | ./*) continue ;; esac

		files=$(find "$dir" -maxdepth 1 -type f \( -iname '*LICEN[CS]E*' -o -iname 'COPYING*' -o -iname 'NOTICE*' -o -iname 'PATENTS*' \) | sort)
		if [ -z "$files" ]; then
			echo "no license file found for $path $version" >&2
			exit 1
		fi

		printf '\n## %s %s\n' "$path" "$version"
		for f in $files; do
			printf '\n```text\n'
			cat "$f"
			printf '\n```\n'
		done
	done
} >"$out"
