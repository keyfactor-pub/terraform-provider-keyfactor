#!/usr/bin/env bash
# Generates a stable Ed448 private key and CSR for use with the
# hashicorp/external data source.
#
# main.tf only calls this when var.enable_ed448 is true (default false): the
# kfclab CA rejects Ed448 and not every OpenSSL can generate it (see below).
#
# The private key is written to .ed448_key.pem once and reused on
# subsequent calls (Ed448 signatures are deterministic per RFC 8032,
# so the same key + subject always produces the same CSR bytes).
#
# Input (stdin): JSON object with {"suffix": "..."}
# Output (stdout): JSON object with {"csr": "<PEM with \\n escaping>"}
# On failure: a message on stderr (terraform shows it as "Program stderr") and exit 1.
#
# Requirements: an OpenSSL (not LibreSSL) >= 1.1.1 that knows Ed448, python3.
# macOS's /usr/bin/openssl is LibreSSL, which has no Ed448 ("Algorithm ed448 not
# found"); put a real OpenSSL first on PATH (e.g. Homebrew's openssl@3).

set -euo pipefail

fail() {
  echo "gen_ed448_csr.sh: $*" >&2
  exit 1
}

command -v openssl >/dev/null 2>&1 || fail "openssl not found on PATH; Ed448 needs OpenSSL >= 1.1.1 (leave enable_ed448 = false to skip Ed448)"
command -v python3 >/dev/null 2>&1 || fail "python3 not found on PATH"

input=$(cat)
suffix=$(python3 -c "import sys,json; print(json.load(sys.stdin).get('suffix',''))" <<<"$input")
cn="tf-demo-csr-ed448${suffix}.example.com"
keyfile="$(cd "$(dirname "$0")" && pwd)/.ed448_key.pem"

errfile=$(mktemp)
trap 'rm -f "$errfile"' EXIT

ossl_version=$(openssl version 2>&1 || true)
no_ed448_hint="Ed448 needs OpenSSL >= 1.1.1; LibreSSL (macOS /usr/bin/openssl) does not support it. Put an OpenSSL >= 1.1.1 first on PATH (e.g. Homebrew's openssl@3), or leave enable_ed448 = false."

# Generate the private key once; reuse on subsequent calls.
if [ ! -f "$keyfile" ]; then
  if ! openssl genpkey -algorithm ed448 -out "$keyfile" 2>"$errfile"; then
    rm -f "$keyfile"
    fail "'${ossl_version}' could not generate an Ed448 key. openssl said: $(head -n 4 "$errfile" | tr '\n' ' '). ${no_ed448_hint}"
  fi
fi

# Generate the CSR (deterministic for Ed448).
if ! csr=$(openssl req -new -key "$keyfile" -subj "/CN=${cn}" 2>"$errfile"); then
  fail "'${ossl_version}' could not create an Ed448 CSR from ${keyfile}. openssl said: $(head -n 4 "$errfile" | tr '\n' ' '). ${no_ed448_hint} If ${keyfile} was left by a failed run, delete it and retry."
fi

# Emit JSON. python3 handles newline escaping correctly.
python3 -c "import sys, json; print(json.dumps({'csr': sys.argv[1]}))" "$csr"
