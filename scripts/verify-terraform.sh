#!/bin/sh
set -eu

repo_root=$(CDPATH= cd -- "$(dirname "$0")/.." && pwd)
terraform_image=${TERRAFORM_IMAGE:-hashicorp/terraform:1.13.5}
terraform_bin=${TERRAFORM_BIN:-}

if [ -z "$terraform_bin" ] && command -v terraform >/dev/null 2>&1; then
	terraform_bin=$(command -v terraform)
fi
if [ -z "$terraform_bin" ]; then
	command -v docker >/dev/null 2>&1 || {
		echo 'Terraform verification requires terraform or Docker' >&2
		exit 1
	}
fi

work=$(mktemp -d "${TMPDIR:-/tmp}/ampule-terraform.XXXXXX")
cleanup() {
	rm -rf -- "$work"
}
trap cleanup EXIT HUP INT TERM

mkdir -p "$work/deploy"
cp -R "$repo_root/deploy/terraform" "$work/deploy/terraform"
cp -R "$repo_root/deploy/aws" "$work/deploy/aws"

run_terraform() {
	root=$1
	shift
	if [ -n "$terraform_bin" ]; then
		(cd "$work/deploy/terraform/$root" && "$terraform_bin" "$@")
	else
		docker run --rm \
			-v "$work:/work" \
			-w "/work/deploy/terraform/$root" \
			"$terraform_image" "$@"
	fi
}

run_terraform . fmt -check -recursive
for root in modules/aws-foundation modules/execution-pool examples/existing-eks; do
	run_terraform "$root" init -backend=false -input=false >/dev/null
	run_terraform "$root" validate
	run_terraform "$root" test
done

echo 'Ampule Terraform format, validation, and mock-provider tests passed'
