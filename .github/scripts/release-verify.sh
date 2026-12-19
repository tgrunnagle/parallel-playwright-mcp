#!/usr/bin/env bash
# Verifies a published release (task release:verify VERSION=X.Y.Z).
#
#   release-verify.sh <version> [repo]
#
# For a release made by release.yml on workflow_dispatch (everything after
# v0.2.0), every signature and attestation must come from the commit the
# vX.Y.Z tag names (the certificates' workflow SHA, or the attestations'
# source digest), and it checks:
#
#   - the tag: an annotated tag of that name, signed with gitsign by
#     release.yml@refs/heads/main
#   - digests.json, checksums.txt, and every SBOM against the release assets'
#     attestation (release-assets.sigstore.json), signed by release.yml, and
#     that digests.json names this version
#   - checksums.txt against its cosign bundle, signed by release.yml, and every
#     other asset against checksums.txt
#   - the six server archives, by exact name, and each one's build provenance
#     attestation, by release-artifacts.yml
#   - the image index digests.json names: that :X.Y.Z resolves to it, that its
#     platform manifests are the ones digests.json names, its cosign signature
#     and build provenance attestation, and each platform's SBOM attestation,
#     by release-artifacts.yml
#
# v0.2.0 was signed by release.yml on its tag push
# (release.yml@refs/tags/v0.2.0): it has no tag signature, digests.json, or
# assets' attestation, and its commit and image digest are fixed here, so
# moving its tag changes nothing that is checked. v0.1.0 and v0.1.1 carry no
# signatures. The kind of release is decided by its version, never by its
# assets or tag, which anyone with contents: write could replace.
#
# Needs bash 3.2 or later, gh (logged in), cosign v3, jq, curl, and sha256sum,
# plus git and gitsign 0.16.0 or later for releases after v0.2.0. While the
# package is private, cosign and gh read the registry with Docker's
# credentials (docker login ghcr.io), and the manifest reads here fall back to
# gh's token, which needs read:packages (gh auth refresh -s read:packages).
set -euo pipefail

version=${1:-}
version=${version#v}
repo=${2:-tgrunnagle/parallel-playwright-mcp}
if [ -z "$version" ]; then
  echo "Usage: task release:verify VERSION=X.Y.Z" >&2
  exit 1
fi
tag="v$version"
release_workflow=.github/workflows/release.yml
artifacts_workflow=.github/workflows/release-artifacts.yml
issuer=https://token.actions.githubusercontent.com
# Image paths are lowercase; the certificate identity and --repo keep the
# repository name as given. (tr, not ${repo,,}, which needs bash 4.)
repo_lower=$(printf '%s' "$repo" | tr '[:upper:]' '[:lower:]')
image="ghcr.io/$repo_lower"

kind=current
legacy_commit=""
legacy_digest=""
case "$tag" in
  v0.1.0 | v0.1.1)
    echo "$tag was published before releases were signed; there is nothing to verify." >&2
    exit 1
    ;;
  v0.2.0)
    kind=legacy
    legacy_commit=3b694791b453d5af7957165847db6d8f7265ec85
    legacy_digest=sha256:1afc3fe5ccf29453334d9754189d5798cbcd55bb0871eaee8d10d1a137b5f7e9
    ;;
esac

tools=(gh cosign jq curl sha256sum)
if [ "$kind" = current ]; then
  tools+=(git gitsign)
fi
for tool in "${tools[@]}"; do
  command -v "$tool" > /dev/null || { echo "$tool is not installed." >&2; exit 1; }
done
if [ "$kind" = current ]; then
  # gitsign before 0.16.0 has a verify-tag advisory (GHSA-7rmh-48mx-2vwc).
  # sed reads all of the output: a pipe closed early makes gitsign fail.
  gitsign_version=$(gitsign version | sed -n '1s/^gitsign version v//p' | tr -d '\r')
  if [ "$(printf '%s\n' 0.16.0 "$gitsign_version" | sort -V | head -n 1)" != 0.16.0 ]; then
    echo "gitsign $gitsign_version is too old; 0.16.0 or later is needed." >&2
    exit 1
  fi
fi

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
assets="$work/assets"
gh release download "$tag" --repo "$repo" --dir "$assets"
# The commit the tag names; every signature and attestation must be from it.
# A native gh or jq on Windows can end its output with CRLF.
tagged_commit=$(gh api "repos/$repo/commits/$tag" --jq .sha | tr -d '\r')

if [ "$kind" = current ]; then
  commit=$tagged_commit
  identity_ref=refs/heads/main
  signer=$artifacts_workflow
else
  commit=$legacy_commit
  identity_ref="refs/tags/$tag"
  signer=$release_workflow
fi
identity() { echo "https://github.com/$repo/$1@$identity_ref"; }
echo "$tag -> $commit ($identity_ref)"

failed=0
check() {
  local name=$1
  shift
  local out
  if out=$("$@" 2>&1); then
    echo "  ok    $name"
  else
    echo "  FAIL  $name"
    echo "$out" | sed 's/^/        /'
    failed=1
  fi
}

# A pull token for the image: anonymous for a public package, else with gh's
# token (read:packages), passed to curl on stdin rather than on its command
# line, where other local users could read it.
registry_token() {
  local url="https://ghcr.io/token?service=ghcr.io&scope=repository:$repo_lower:pull" body login secret
  if ! body=$(curl -fsS "$url" 2> /dev/null); then
    login=$(gh api user --jq .login | tr -d '\r') || return 1
    secret=$(gh auth token | tr -d '\r') || return 1
    body=$(printf 'user = "%s:%s"\n' "$login" "$secret" | curl -fsS -K - "$url") || {
      echo "ghcr.io gave no pull token; for a private package run gh auth refresh -s read:packages."
      return 1
    }
  fi
  jq -r .token <<< "$body" | tr -d '\r'
}

if [ "$kind" = legacy ]; then
  echo "tag $tag"
  verify_legacy_tag() {
    if [ "$tagged_commit" != "$commit" ]; then
      echo "$tag now names $tagged_commit; it was released at $commit."
      return 1
    fi
  }
  check "tag names the released commit" verify_legacy_tag
fi

if [ "$kind" = current ]; then
  echo "tag $tag"
  git init -q "$work/repo"
  git -C "$work/repo" fetch -q --depth=1 "https://github.com/$repo.git" "refs/tags/$tag:refs/tags/$tag"
  verify_tag() {
    local tagged named
    tagged=$(git -C "$work/repo" rev-parse "$tag^{commit}" | tr -d '\r')
    if [ "$tagged" != "$commit" ]; then
      echo "The fetched tag names $tagged, GitHub says $commit."
      return 1
    fi
    if [ "$(git -C "$work/repo" cat-file -t "refs/tags/$tag" | tr -d '\r')" != tag ]; then
      echo "$tag is a lightweight tag, not a signed annotated tag."
      return 1
    fi
    # gitsign does not compare the signed tag name with the ref, so a ref could
    # point at another release's signed tag object.
    named=$(git -C "$work/repo" cat-file tag "refs/tags/$tag" | sed -n '/^$/q;s/^tag //p' | tr -d '\r')
    if [ "$named" != "$tag" ]; then
      echo "refs/tags/$tag points at the signed tag object of '$named'."
      return 1
    fi
    (cd "$work/repo" && gitsign verify-tag "$tag" \
      --certificate-identity "$(identity "$release_workflow")" --certificate-oidc-issuer "$issuer" \
      --certificate-github-workflow-repository "$repo" \
      --certificate-github-workflow-sha "$commit")
  }
  check "gitsign signature" verify_tag

  echo "release assets"
  bundle="$assets/release-assets.sigstore.json"
  # gh accepts a file that matches any subject of the bundle, so each file is
  # also matched to the subject of its own name, read once the bundle has
  # verified. (check runs these in an if, where set -e does not apply: each
  # step returns.)
  verify_asset() {
    local want have
    if [ ! -f "$bundle" ]; then
      echo "The release has no release-assets.sigstore.json."
      return 1
    fi
    gh attestation verify "$assets/$1" --bundle "$bundle" \
      --repo "$repo" --signer-workflow "$repo/$release_workflow" --source-ref refs/heads/main \
      --source-digest "$commit" || return 1
    # A native jq on Windows ends the payload with CRLF, which base64 rejects.
    want=$(jq -r '.dsseEnvelope.payload' "$bundle" | tr -d '\r' | base64 -d \
      | jq -r --arg n "$1" '.subject[] | select((.name | split("/") | last) == $n) | .digest.sha256' \
      | tr -d '\r') || return 1
    # From stdin: for a file name with a backslash (a Windows temp path),
    # sha256sum escapes its output line with a leading backslash.
    have=$(sha256sum < "$assets/$1" | cut -d' ' -f1) || return 1
    if [ -z "$want" ] || [ "$want" != "$have" ]; then
      echo "$1 has sha256 $have; the attestation's subject $1 has '${want}'."
      return 1
    fi
  }
  attested=(digests.json checksums.txt)
  for file in "$assets"/*.sbom.spdx.json; do
    [ -f "$file" ] && attested+=("$(basename "$file")")
  done
  for asset in "${attested[@]}"; do
    check "$asset attestation" verify_asset "$asset"
  done
  # Assets of another version built from the same commit carry valid
  # attestations too; digests.json says which version they are.
  verify_version() {
    local named
    named=$(jq -r '.version // ""' "$assets/digests.json" | tr -d '\r') || return 1
    if [ "$named" != "$version" ]; then
      echo "digests.json is for version '$named', not $version."
      return 1
    fi
  }
  check "digests.json names $version" verify_version
fi

echo "checksums.txt"
check "cosign signature" cosign verify-blob "$assets/checksums.txt" \
  --bundle "$assets/checksums.txt.sigstore.json" \
  --certificate-identity "$(identity "$release_workflow")" --certificate-oidc-issuer "$issuer" \
  --certificate-github-workflow-repository "$repo" \
  --certificate-github-workflow-sha "$commit"
verify_checksums() {
  local listed name
  (cd "$assets" && tr -d '\r' < checksums.txt | sha256sum --check --quiet) || return 1
  listed=$(tr -d '\r' < "$assets/checksums.txt" | awk '{n = $2; sub(/^\*/, "", n); print n}')
  for file in "$assets"/*; do
    name=$(basename "$file")
    case "$name" in
      checksums.txt | checksums.txt.sigstore.json | release-assets.sigstore.json) continue ;;
    esac
    if ! grep -qxF "$name" <<< "$listed"; then
      echo "$name is a release asset checksums.txt does not list."
      return 1
    fi
  done
}
check "every asset matches" verify_checksums

echo "server archives"
for platform in linux_amd64 linux_arm64 darwin_amd64 darwin_arm64 windows_amd64 windows_arm64; do
  ext=.tar.gz
  case "$platform" in windows_*) ext=.zip ;; esac
  name="playwright-mcp-server_${version}_${platform}${ext}"
  if [ ! -f "$assets/$name" ]; then
    echo "  FAIL  $name is missing"
    failed=1
    continue
  fi
  check "$name provenance" gh attestation verify "$assets/$name" \
    --repo "$repo" --signer-workflow "$repo/$signer" --source-ref "$identity_ref" \
    --source-digest "$commit"
done
if [ "$kind" = legacy ]; then
  # v0.2.0 attested its binary SBOMs alongside its archives.
  for sbom in "$assets"/playwright-mcp-server_"$version"_*.sbom.spdx.json; do
    check "$(basename "$sbom") provenance" gh attestation verify "$sbom" \
      --repo "$repo" --signer-workflow "$repo/$signer" --source-ref "$identity_ref" \
      --source-digest "$commit"
  done
fi

if [ "$kind" = current ]; then
  digest=$(jq -er .image "$assets/digests.json" | tr -d '\r')
else
  digest=$legacy_digest
fi
ref="$image@$digest"
echo "$ref"
if ! curl -fsS -o /dev/null "https://ghcr.io/token?service=ghcr.io&scope=repository:$repo_lower:pull" 2> /dev/null; then
  echo "  note  ghcr.io refuses an anonymous pull of $image: the image checks need docker login ghcr.io and gh auth refresh -s read:packages."
fi
# The repository and commit checks matter for a reusable workflow: the identity
# names the called workflow, and the extensions name the caller's run.
check "cosign signature" cosign verify "$ref" \
  --certificate-identity "$(identity "$signer")" --certificate-oidc-issuer "$issuer" \
  --certificate-github-workflow-repository "$repo" \
  --certificate-github-workflow-sha "$commit"
check "build provenance attestation" gh attestation verify "oci://$ref" \
  --repo "$repo" --signer-workflow "$repo/$signer" --source-ref "$identity_ref" \
  --source-digest "$commit"

# The release notes say docker pull <image>:X.Y.Z, so that tag must name the
# verified digest.
verify_image_tag() {
  local token tagged
  token=$(registry_token) || { echo "$token"; return 1; }
  tagged=$(curl -fsS -I -H "Authorization: Bearer $token" \
    -H "Accept: application/vnd.oci.image.index.v1+json,application/vnd.docker.distribution.manifest.list.v2+json,application/vnd.oci.image.manifest.v1+json,application/vnd.docker.distribution.manifest.v2+json" \
    "https://ghcr.io/v2/$repo_lower/manifests/$version" \
    | tr -d '\r' | awk 'tolower($1) == "docker-content-digest:" {print $2}') || {
    echo "ghcr.io refused the manifest; for a private package run gh auth refresh -s read:packages."
    return 1
  }
  if [ "$tagged" != "$digest" ]; then
    echo "$image:$version names '$tagged'."
    return 1
  fi
}
check ":$version names this digest" verify_image_tag

if [ "$kind" = current ]; then
  # The platform manifests digests.json names must be the index's own.
  verify_platforms() {
    local token have want
    token=$(registry_token) || { echo "$token"; return 1; }
    curl -fsS -H "Authorization: Bearer $token" \
      -H "Accept: application/vnd.oci.image.index.v1+json,application/vnd.docker.distribution.manifest.list.v2+json" \
      -o "$work/index.json" "https://ghcr.io/v2/$repo_lower/manifests/$digest" || {
      echo "ghcr.io refused the manifest; for a private package run gh auth refresh -s read:packages."
      return 1
    }
    if [ "sha256:$(sha256sum < "$work/index.json" | cut -d' ' -f1)" != "$digest" ]; then
      echo "The index fetched for $ref does not hash to that digest."
      return 1
    fi
    have=$(jq -cS '[.manifests[] | select(.platform.os == "linux") | {key: "linux/\(.platform.architecture)", value: .digest}] | from_entries' "$work/index.json" | tr -d '\r')
    want=$(jq -cS '.platforms' "$assets/digests.json" | tr -d '\r')
    if [ "$have" != "$want" ]; then
      echo "The index has $have; digests.json names $want."
      return 1
    fi
  }
  check "platform manifests match digests.json" verify_platforms
  for platform in linux/amd64 linux/arm64; do
    platform_digest=$(jq -er --arg p "$platform" '.platforms[$p]' "$assets/digests.json" | tr -d '\r')
    check "$platform SBOM attestation" gh attestation verify "oci://$image@$platform_digest" \
      --repo "$repo" --signer-workflow "$repo/$signer" --source-ref "$identity_ref" \
      --source-digest "$commit" --predicate-type https://spdx.dev/Document/v2.3
  done
fi

if [ "$failed" -ne 0 ]; then
  echo "$tag failed verification." >&2
  exit 1
fi
echo "$tag verified."
