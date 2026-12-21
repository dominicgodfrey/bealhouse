#!/usr/bin/env bash
# Inner-quality drift signals (see CLAUDE.md, "Core flows live in one place").
# Counts that should stay at their baseline or go down. Run before a merge: a
# rise means a money, status or date rule was written again somewhere new.
# Read-only, seconds to run.
set -u
cd "$(dirname "$0")/.."
go_src() { git ls-files '*.go' | grep -v -E '_test\.go$|internal/db/gen/|internal/stay/|internal/pricing/'; }
web_src() { git ls-files 'web/src/*.ts' 'web/src/*.tsx'; }
count() { printf '%-60s %s\n' "$1" "$2"; }

count "money math on totals outside stay/pricing (Go)"        "$(go_src | xargs grep -nE 'TotalCents *- ' | wc -l)"
count "money math on totals in the web"                       "$(web_src | xargs grep -nE 'totalCents *- ' | wc -l)"
count "raw booking status strings outside package stay"       "$(go_src | xargs grep -nE '== *"(pending|confirmed|cancelled|expired)"' | wc -l)"
count "web re-deriving a server rule (status === 'confirmed' &&)" "$(web_src | xargs grep -nE "status === 'confirmed' *&&" | wc -l)"
count "policy figures typed as text (12pm, seven days)"       "$(git ls-files 'web/src/*' 'internal/*.go' 'internal/*.html' | grep -v _test | xargs grep -nE '12pm|seven days' | wc -l)"
count "web new Date( (civil dates should be strings)"         "$(web_src | xargs grep -n 'new Date(' | wc -l)"
count "time.Now() in money and booking packages"              "$(git ls-files 'internal/payments/*.go' 'internal/booking/*.go' | grep -v _test | xargs grep -n 'time.Now()' | wc -l)"
count "empty catches in the web"                              "$(web_src | xargs grep -nE 'catch *(\(\w*\))? *\{ *\}|\.catch\(\(\) *=>' | wc -l)"
count "web money/date unit test files (should grow)"          "$(ls web/unit/*.test.ts 2>/dev/null | wc -l)"
