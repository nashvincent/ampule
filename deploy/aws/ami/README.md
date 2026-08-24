# Ampule execution-host AMI

This Packer template creates the x86_64 host used by an Ampule AWS execution
pool. The AMI is generic and contains no tenant or provider credentials.

Build the three static Linux binaries and the versioned amd64 guest image first:

```sh
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o release/node-agent-linux-amd64 ./cmd/node-agent
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o release/model-relay-linux-amd64 ./cmd/model-relay
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o release/jailer-helper-linux-amd64 ./cmd/jailer-helper
```

Build the guest on an x86_64 Linux builder with `squashfs-tools`, setting
`AMPULE_GUEST_ARCHITECTURE=amd64`. Record its SHA-256 and place it in the same
release directory as `execution-plane-ubuntu-v0.7.2-amd64.ext4`.

Generate the release checksum inventory, SPDX 2.3 SBOM, and unsigned
SLSA-provenance statement before the Packer build:

```sh
python3 deploy/aws/ami/generate-release-metadata.py \
  --artifact-dir release --source-revision "$(git rev-parse HEAD)"
```

CI must sign/publish those files with its workload identity. The generator
does not pretend that a developer workstation is a trusted attestation signer.

Copy `example.auto.pkrvars.hcl` outside the repository, replace every value,
then run:

```sh
packer init deploy/aws/ami/execution-host.pkr.hcl
packer validate -var-file=/secure/path/ampule.pkrvars.hcl deploy/aws/ami/execution-host.pkr.hcl
packer build -var-file=/secure/path/ampule.pkrvars.hcl deploy/aws/ami/execution-host.pkr.hcl
```

The source AMI ID and owner are exact inputs. The build uses a private subnet,
does not assign a public IP, enforces IMDSv2 on the builder and output AMI, and
verifies every Ampule/Firecracker/kernel/guest input before installation.

The launch template must enable EC2 nested virtualization, use an instance type
supported by AWS (Ampule's default is C8i), attach the least-privilege S3 and
Secrets Manager instance role, and render `../runtime/cloud-init.yaml.tftpl`.

`manifest.json` and the installed checksum inventory are provenance inputs, not
evidence that an AMI was built. An AWS release is verified only after the
ephemeral fleet proof boots a real jailed Firecracker microVM.
