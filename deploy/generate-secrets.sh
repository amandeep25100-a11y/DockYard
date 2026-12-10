#!/usr/bin/env bash
# Generate the master encryption key for a production install.
#
# The key is 32 random bytes, base64-encoded, in a file that is readable by the
# Dockyard containers only. It is never written to PostgreSQL and must not be
# stored inside a database backup. Keep a separate copy: without it, encrypted
# project secrets cannot be decrypted.
set -euo pipefail

DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
KEY="$DIR/secrets/encryption.key"

if [ -f "$KEY" ]; then
  echo "refusing to overwrite the existing key at $KEY" >&2
  echo "if you are rotating, follow docs/SECRETS_MANAGEMENT.md instead" >&2
  exit 1
fi

mkdir -p "$DIR/secrets"
chmod 700 "$DIR/secrets"
head -c 32 /dev/urandom | base64 | tr -d '\n' >"$KEY"
chmod 600 "$KEY"
echo "wrote a new 32-byte key to $KEY"
echo "back it up separately from the database; losing it makes stored secrets unreadable"
