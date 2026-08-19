#!/bin/sh
set -eu

node_version=22.23.2
mock_llm_version=0.1.29
mock_llm_commit=82901f8
mock_llm_sha512=e6369a470fa0ae509a52f1b6f4aef36c8dd2285b38d4f68da336a5a9bbcf6f0f53b4c648ac64cf17596198e2095b782e63c7a96d7e616e1d7155a594fb6e88c4
mock_llm_lock_sha256=5d00ee52fd1e1d266a7d37b74ad60642783c475bd06263c7ab5c91b8fce61bc1
cache_dir=/var/cache/ampule/mock-llm
install_dir="/opt/ampule/mock-llm/${mock_llm_version}-${mock_llm_commit}"
install_marker="$install_dir/.ampule-installed"
lock_path=${AMPULE_MOCK_LLM_LOCK_PATH:-/tmp/ampule-model-relay-setup/mock-llm-package-lock.json}

case "$(uname -m)" in
aarch64|arm64)
	node_arch=arm64
	node_sha256=fff4078c5def658577f92c88db7db3bc0072924bfb93fe52c1e744a54e94abb8
	;;
x86_64|amd64)
	node_arch=x64
	node_sha256=d60acfe00a2932254bb0ad20e01b0d74397a0875595de719654b214f4b03f307
	;;
*)
	echo "unsupported Lima architecture: $(uname -m)" >&2
	exit 1
	;;
esac

node_archive="node-v${node_version}-linux-${node_arch}.tar.xz"
node_url="https://nodejs.org/dist/v${node_version}/${node_archive}"
node_dir="/opt/ampule/node-v${node_version}-linux-${node_arch}"
mock_llm_archive="mock-llm-${mock_llm_version}.tgz"
mock_llm_url="https://registry.npmjs.org/@dwmkerr/mock-llm/-/${mock_llm_archive}"

download_and_verify() {
	url=$1
	destination=$2
	digest_command=$3
	expected_digest=$4

	if [ -f "$destination" ] && ! printf '%s  %s\n' "$expected_digest" "$destination" | "$digest_command" -c - >/dev/null 2>&1; then
		echo "cached download checksum mismatch: $destination" >&2
		exit 1
	fi
	if [ ! -f "$destination" ]; then
		curl --fail --location --retry 3 --output "${destination}.partial" "$url"
		printf '%s  %s\n' "$expected_digest" "${destination}.partial" | "$digest_command" -c -
		mv "${destination}.partial" "$destination"
	fi
	printf '%s  %s\n' "$expected_digest" "$destination" | "$digest_command" -c -
}

install -d -m 0755 "$cache_dir" /opt/ampule/mock-llm
download_and_verify "$node_url" "$cache_dir/$node_archive" sha256sum "$node_sha256"
download_and_verify "$mock_llm_url" "$cache_dir/$mock_llm_archive" sha512sum "$mock_llm_sha512"

[ -f "$lock_path" ] || {
	echo "mock-llm package lock not found: $lock_path" >&2
	exit 1
}

if [ ! -x "$node_dir/bin/node" ]; then
	tar -xJf "$cache_dir/$node_archive" -C /opt/ampule
fi
[ "$("$node_dir/bin/node" --version)" = "v$node_version" ] || {
	echo "Node.js version mismatch under $node_dir" >&2
	exit 1
}

printf '%s  %s\n' "$mock_llm_lock_sha256" "$lock_path" | sha256sum -c -

if [ ! -f "$install_marker" ]; then
	install -d -m 0755 "$install_dir"
	tar -xzf "$cache_dir/$mock_llm_archive" --strip-components=1 -C "$install_dir"
	install -m 0644 "$lock_path" "$install_dir/package-lock.json"
	env \
		HOME=/tmp \
		npm_config_cache="$cache_dir/npm" \
		"$node_dir/bin/node" \
		"$node_dir/lib/node_modules/npm/bin/npm-cli.js" \
		ci --prefix "$install_dir" --omit=dev --ignore-scripts --no-audit --no-fund
fi

actual_version=$("$node_dir/bin/node" -p \
	"require('$install_dir/package.json').version")
[ "$actual_version" = "$mock_llm_version" ] || {
	echo "mock-llm version mismatch: $actual_version" >&2
	exit 1
}
touch "$install_marker"

# Give the systemd unit one stable path on both supported architectures.
ln -sfn "node-v${node_version}-linux-${node_arch}" "/opt/ampule/node-v${node_version}"
