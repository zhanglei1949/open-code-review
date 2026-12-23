#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
# Copyright 2026 alibaba/open-code-review Contributors

set -euo pipefail

source_dir=${1-}
model_dir=${2-}
goos=${3:?Missing GOOS}
goarch=${4:?Missing GOARCH}
archive_output=${5-}
source_ref=codex/ocr-converged-eval
revision=91f111949a3e8243a7fcaaea366678a4e2642cbd
model_revision=e9d2a44ca6a05ac6685f3b23709ea57eb7352d5b
archive=zg-linux-amd64.tar.gz
checksum_lock=scripts/zg-linux-amd64.sha256
glibc_baseline=2.28
archive_url="https://github.com/zhanglei1949/zvec-grep/releases/download/ocr-zg-$revision-stdio-v1/$archive"

cd "$(dirname "$0")/.."
case "$goos/$goarch" in
    linux/amd64)
        payload=cmd/opencodereview/zg-payload-linux-amd64
        profile=release
        output=release
        libraries=(libzvec_c_api.so libonnxruntime.so.1 libpdfium.so)
        ;;
    darwin/arm64|darwin/amd64)
        payload=cmd/opencodereview/zg-payload
        profile=dev
        output=debug
        libraries=(libzvec_c_api.dylib libonnxruntime.1.dylib libpdfium.dylib)
        ;;
    *) echo "Embedded ZG is unavailable for $goos/$goarch" >&2; exit 1 ;;
esac

scratch=$(mktemp -d "${payload}.XXXXXX")
trap 'rm -rf "$scratch"' EXIT
staging="$scratch/payload"
model_cache="models/model2vec/minishlab--potion-code-16M-v2/$model_revision"
notices=(onnxruntime-LICENSE onnxruntime-ThirdPartyNotices.txt pdfium-ThirdPartyNotices.txt)
files=(zg "${libraries[@]}" "$model_cache/model.safetensors" "$model_cache/tokenizer/tokenizer.json"
       licenses/zvec-grep-LICENSE)
for notice in "${notices[@]}"; do
    files+=("licenses/$notice")
done
mkdir -p "$staging/$model_cache/tokenizer" "$staging/licenses"

if command -v sha256sum >/dev/null; then
    sha256=(sha256sum)
else
    sha256=(shasum -a 256)
fi

stage_from_source() {
    : "${source_dir:?Set ZG_SOURCE to the pinned zvec-grep checkout}"
    : "${model_dir:?Set ZG_MODEL_DIR to the pinned Model2Vec artifact directory}"
    case "$(uname -s)/$(uname -m):$goos/$goarch" in
        Linux/x86_64:linux/amd64|Darwin/arm64:darwin/arm64|Darwin/x86_64:darwin/amd64) ;;
        *) echo "Building ZG from source requires a matching host for $goos/$goarch" >&2; return 1 ;;
    esac
    if [[ "$goos/$goarch" == linux/amd64 && "$(getconf GNU_LIBC_VERSION)" != "glibc $glibc_baseline" ]]; then
        echo "Build the Linux ZG payload in the ZG manylinux builder with glibc $glibc_baseline" >&2
        return 1
    fi

    local actual status
    actual=$(git -C "$source_dir" rev-parse HEAD)
    status=$(git -C "$source_dir" status --porcelain)
    if [[ "$actual" != "$revision" || -n "$status" ]]; then
        echo "ZG_SOURCE must be a clean checkout of $revision from $source_ref" >&2
        return 1
    fi
    cp "$model_dir/model.safetensors" "$staging/$model_cache/model.safetensors"
    cp "$model_dir/tokenizer/tokenizer.json" "$staging/$model_cache/tokenizer/tokenizer.json"

    # Apply OCR's transport change to an exported tree so the pinned checkout
    # and its retrieval code remain the source of record.
    source_dir=$(cd "$source_dir" && pwd -P)
    local patched_source="$PWD/$scratch/source"
    local target="$source_dir/rust/target"
    mkdir "$patched_source"
    git -C "$source_dir" archive "$revision" | tar -xf - -C "$patched_source"
    git -C "$patched_source" init -q
    git -C "$patched_source" apply --whitespace=error "$PWD/scripts/zg-stdio-direct.patch"
    (
        cd "$patched_source/rust"
        CARGO_TARGET_DIR="$target" cargo build --locked --package zg --profile "$profile"
    )
    local build="$target/$output"
    cp "$build/zg" "$staging/zg"
    for library in "${libraries[@]}"; do
        cp -L "$build/$library" "$staging/$library"
    done
    cp "$patched_source/LICENSE" "$staging/licenses/zvec-grep-LICENSE"
    for notice in "${notices[@]}"; do
        cp "$build/licenses/$notice" "$staging/licenses/$notice"
    done
    if [[ "$goos/$goarch" == linux/amd64 ]]; then
        python3 "$patched_source/rust/scripts/check-glibc.py" "$staging" --max "$glibc_baseline"
    fi
}

stage_from_package() {
    if [[ ! -f "$checksum_lock" ]]; then
        echo "Record the verified Linux ZG bundle digest in $checksum_lock before building" >&2
        return 1
    fi
    local expected actual
    expected=$(cat "$checksum_lock")
    if [[ ! "$expected" =~ ^[0-9a-f]{64}$ ]]; then
        echo "Invalid pinned SHA256 in $checksum_lock" >&2
        return 1
    fi

    if ! curl --disable --fail --silent --show-error --location --proto '=https' --proto-redir '=https' \
        "$archive_url" --output "$scratch/$archive"; then
        echo "Could not download the pinned ZG bundle from $archive_url" >&2
        return 1
    fi
    actual=$("${sha256[@]}" "$scratch/$archive" | awk '{print $1}')
    if [[ "$actual" != "$expected" ]]; then
        echo "SHA256 mismatch for $archive" >&2
        return 1
    fi

    # Copy only the expected members, never paths or links from the archive.
    gzip -dc "$scratch/$archive" > "$scratch/bundle.tar"
    local file
    for file in "${files[@]}"; do
        tar -xOf "$scratch/bundle.tar" "$file" > "$staging/$file"
    done
}

if [[ -n "$source_dir$model_dir$archive_output" || "$goos/$goarch" != linux/amd64 ]]; then
    stage_from_source
else
    stage_from_package
fi

for file in "${files[@]}"; do
    if [[ ! -s "$staging/$file" ]]; then
        echo "Missing or empty ZG payload file: $file" >&2
        exit 1
    fi
done
if [[ "$goos/$goarch" == linux/amd64 ]]; then
    for file in zg "${libraries[@]}"; do
        header=$(od -An -N6 -tx1 "$staging/$file" | tr -d '[:space:]')
        machine=$(od -An -j18 -N2 -tx1 "$staging/$file" | tr -d '[:space:]')
        if [[ "$header:$machine" != 7f454c460201:3e00 ]]; then
            echo "Expected a Linux amd64 ELF file: $file" >&2
            exit 1
        fi
    done
fi

(
    cd "$staging/$model_cache"
    "${sha256[@]}" -c <<'CHECKSUMS'
75cf7a6c2171b230ad19b1e7d8e0b1aee86da5a02af8e7cacedd9921d227623c  model.safetensors
107bbdcbad4bff1d299b7a4c3a2fb17c52890688b7dd0e4c9deab79d3c4f3d45  tokenizer/tokenizer.json
CHECKSUMS
)

if [[ -n "$archive_output" ]]; then
    mkdir -p "$(dirname "$archive_output")"
    tar -czf "$archive_output" -C "$staging" "${files[@]}"
    "${sha256[@]}" "$archive_output" | awk '{print $1}' > "$archive_output.sha256"
else
    rm -rf "$payload"
    mv "$staging" "$payload"
fi
