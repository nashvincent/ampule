#!/usr/bin/env python3
"""Generate the checksum, SPDX SBOM, and SLSA-shaped provenance contract.

This tool records release inputs; signing/attestation publication belongs to
the organization's CI identity and is deliberately not faked locally.
"""

import argparse
import datetime
import hashlib
import json
import os
import pathlib
import re


ARTIFACTS = (
    "node-agent-linux-amd64",
    "model-relay-linux-amd64",
    "jailer-helper-linux-amd64",
    "execution-plane-ubuntu-v0.7.3-amd64.ext4",
)


def digest(path: pathlib.Path) -> str:
    value = hashlib.sha256()
    with path.open("rb") as source:
        for chunk in iter(lambda: source.read(1024 * 1024), b""):
            value.update(chunk)
    return value.hexdigest()


def main() -> None:
    parser = argparse.ArgumentParser()
    parser.add_argument("--artifact-dir", required=True, type=pathlib.Path)
    parser.add_argument("--source-revision", required=True)
    arguments = parser.parse_args()
    if not re.fullmatch(r"[a-f0-9]{40,64}", arguments.source_revision):
        parser.error("--source-revision must be a full Git object ID")

    files = []
    for name in ARTIFACTS:
        path = arguments.artifact_dir / name
        if not path.is_file() or path.is_symlink():
            parser.error(f"missing regular release artifact: {path}")
        files.append((name, digest(path)))

    source_date_epoch = os.environ.get("SOURCE_DATE_EPOCH")
    if source_date_epoch is None:
        generated_at = datetime.datetime.now(datetime.timezone.utc)
    elif re.fullmatch(r"[0-9]{1,12}", source_date_epoch):
        generated_at = datetime.datetime.fromtimestamp(int(source_date_epoch), datetime.timezone.utc)
    else:
        parser.error("SOURCE_DATE_EPOCH must be a non-negative Unix timestamp")
    generated = generated_at.replace(microsecond=0).isoformat()
    namespace_seed = hashlib.sha256((arguments.source_revision + json.dumps(files)).encode()).hexdigest()
    checksums = "".join(f"{value}  {name}\n" for name, value in files)
    (arguments.artifact_dir / "SHA256SUMS").write_text(checksums, encoding="utf-8")

    sbom = {
        "spdxVersion": "SPDX-2.3",
        "dataLicense": "CC0-1.0",
        "SPDXID": "SPDXRef-DOCUMENT",
        "name": "ampule-execution-host-release",
        "documentNamespace": f"https://ampule.dev/spdx/{namespace_seed}",
        "creationInfo": {"created": generated, "creators": ["Tool: deploy/aws/ami/generate-release-metadata.py"]},
        "files": [
            {
                "fileName": name,
                "SPDXID": f"SPDXRef-File-{index}",
                "checksums": [{"algorithm": "SHA256", "checksumValue": value}],
            }
            for index, (name, value) in enumerate(files, start=1)
        ],
    }
    (arguments.artifact_dir / "sbom.spdx.json").write_text(json.dumps(sbom, indent=2) + "\n", encoding="utf-8")

    provenance = {
        "_type": "https://in-toto.io/Statement/v1",
        "subject": [{"name": name, "digest": {"sha256": value}} for name, value in files],
        "predicateType": "https://slsa.dev/provenance/v1",
        "predicate": {
            "buildDefinition": {
                "buildType": "https://ampule.dev/build-types/execution-host-release/v1",
                "externalParameters": {"sourceRevision": arguments.source_revision, "architecture": "amd64"},
                "resolvedDependencies": [
                    {"uri": "git+https://github.com/nashvincent/ampule", "digest": {"gitCommit": arguments.source_revision}},
                    {"uri": "deploy/aws/ami/artifacts.lock.json"},
                    {"uri": "guest/v0.7.3/image-manifest-amd64.json"},
                ],
            },
            "runDetails": {
                "builder": {"id": "https://ampule.dev/builders/unassigned"},
                "metadata": {"invocationId": namespace_seed, "startedOn": generated, "finishedOn": generated},
            },
        },
    }
    (arguments.artifact_dir / "provenance.intoto.json").write_text(json.dumps(provenance, indent=2) + "\n", encoding="utf-8")


if __name__ == "__main__":
    main()
