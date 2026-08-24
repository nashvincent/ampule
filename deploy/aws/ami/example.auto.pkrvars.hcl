# Copy this file outside the repository and replace every placeholder. The
# source AMI ID and owner are intentionally exact; no "latest" lookup occurs.
region            = "us-east-1"
source_ami         = "ami-REPLACE"
source_ami_owner   = "099720109477"
subnet_id          = "subnet-REPLACE"
security_group_id  = "sg-REPLACE"
builder_iam_instance_profile = "ampule-packer-ssm"
artifact_dir       = "/absolute/path/to/ampule-release-amd64"
node_agent_sha256  = "REPLACE"
model_relay_sha256 = "REPLACE"
jailer_helper_sha256 = "REPLACE"
guest_image_sha256 = "REPLACE"
