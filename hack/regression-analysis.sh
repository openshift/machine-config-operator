#!/usr/bin/env bash

set -eu

case "${OCP_RELEASE:-}" in
	"")
		echo "Error: OCP_RELEASE is not set. Usage: make regression-analysis OCP_RELEASE=5.1" >&2
		exit 2
		;;
	*[!0-9.]*|.*|*.*.*|*.)
		echo "Error: OCP_RELEASE must use the X.Y format (for example, 5.1)." >&2
		exit 2
		;;
	*.*)
		;;
	*)
		echo "Error: OCP_RELEASE must use the X.Y format (for example, 5.1)." >&2
		exit 2
		;;
esac

REPORT_GROUP_BY="${REPORT_GROUP_BY-tests}"
case "$REPORT_GROUP_BY" in
tests|jobs)
	;;
*)
	echo "Error: REPORT_GROUP_BY must be 'tests' or 'jobs' (got '$REPORT_GROUP_BY')." >&2
	exit 2
	;;
esac

SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
ROOT_DIR="$(cd -- "$SCRIPT_DIR/.." && pwd)"
cd "$ROOT_DIR"

MAKE="${MAKE:-make}"
GOARCH="${GOARCH:-$(uname -m)}"
case "$GOARCH" in
x86_64)
	GOARCH=amd64
	;;
aarch64)
	GOARCH=arm64
	;;
esac

"$MAKE" --no-print-directory machine-config-tests-ext

tmpdir="$(mktemp -d "${TMPDIR:-/tmp}/mco-regression.XXXXXX")"
trap 'rm -f "$tmpdir/raw-output" "$tmpdir/catalog.json"; rmdir "$tmpdir"' EXIT

raw_output="$tmpdir/raw-output"
catalog="$tmpdir/catalog.json"
"_output/linux/$GOARCH/machine-config-tests-ext" list --output=json > "$raw_output"

# The extension may write platform-detection logs to stdout before the JSON.
awk 'BEGIN { json=0 } /^[[:space:]]*\[$/ { json=1 } json { print }' \
	"$raw_output" > "$catalog"

if [ ! -s "$catalog" ]; then
	echo "Error: machine-config-tests-ext did not emit a JSON test catalog." >&2
	exit 1
fi

hack/mco_regression_report.py \
	--catalog "$catalog" \
	--release "$OCP_RELEASE" \
	--group-by "$REPORT_GROUP_BY"
