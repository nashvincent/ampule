#!/bin/sh
set -eu

repo_root=$(CDPATH= cd -- "$(dirname "$0")/.." && pwd)
cd "$repo_root"

required_files='
CLAUDE.md
docs/README.md
docs/product.md
docs/architecture.md
docs/current-state.md
docs/roadmap.md
docs/contribution-map.md
.pi/skills/verify-project-context/SKILL.md
'

for path in $required_files; do
	[ -s "$path" ] || {
		echo "missing or empty project-context file: $path" >&2
		exit 1
	}
done

for heading in VERIFIED IMPLEMENTED 'IN PROGRESS' PLANNED 'Production blockers'; do
	grep -Fq "## $heading" docs/current-state.md || {
		echo "current state is missing section: $heading" >&2
		exit 1
	}
done

for entry in product.md architecture.md current-state.md roadmap.md contribution-map.md; do
	grep -Fq "docs/$entry" CLAUDE.md || {
		echo "CLAUDE.md read order is missing docs/$entry" >&2
		exit 1
	}
done

grep -Fq 'Last updated:' docs/current-state.md
grep -Fq '| Work item | Status | Owner |' docs/contribution-map.md
grep -Fq 'make context-check' CLAUDE.md
grep -Fq 'make context-check' docs/README.md

source_commit=$(sed -n 's/^Source commit: `\([0-9a-f][0-9a-f]*\)`.*/\1/p' docs/current-state.md)
[ -n "$source_commit" ] || {
	echo "current state has no parseable source commit" >&2
	exit 1
}
git cat-file -e "$source_commit^{commit}" 2>/dev/null || {
	echo "current-state source commit does not exist: $source_commit" >&2
	exit 1
}
git merge-base --is-ancestor "$source_commit" HEAD || {
	echo "current-state source commit is not an ancestor of HEAD: $source_commit" >&2
	exit 1
}

for link in $(grep -rhoE '\[[^]]+\]\([^):#]+\)' README.md CLAUDE.md docs | sed -E 's/^.*\(([^)]+)\)$/\1/' | sort -u); do
	case "$link" in
		docs/*|api/*|CLAUDE.md|README.md|LICENSE) target=$link ;;
		*) target="docs/$link" ;;
	esac
	[ -e "$target" ] || {
		echo "broken local Markdown link: $link" >&2
		exit 1
	}
done

echo "Ampule project context verified"
