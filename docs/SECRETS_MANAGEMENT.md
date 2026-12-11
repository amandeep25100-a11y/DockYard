# Secrets and master-key management

Dockyard encrypts project environment variables and provider tokens before they
reach PostgreSQL. This page describes the format, the keyring, rotation, and the
recovery procedures. It describes what the code does; every claim here is
covered by a test named in the last section.

## 1. What is encrypted

| Data | Table | Column | Context (authenticated) |
|---|---|---|---|
| Project environment variable | `env_vars` | `value_enc` | `env:<project id>:<KEY>` |
| GitHub connection token | `repository_connections` | `token_enc` | `github:<org id>` |

Nothing else is encrypted. Passwords are hashed with Argon2id, not encrypted.

## 2. Ciphertext format

AES-256-GCM. New ciphertext is an envelope:

```
magic "\x89DKY" | format byte (1) | key version (uint16, big endian) | nonce (12 B) | ciphertext + 16 B tag
```

- The nonce comes from `crypto/rand` for every record. A nonce is never reused.
- The context string is passed as authenticated additional data, so a
  ciphertext copied from one row is rejected in another row.
- The key version is inside the ciphertext, so it survives a database backup and
  a restore into another installation.
- Records written before key versioning existed are `nonce || ciphertext` with no
  header. They are read as **key version 1**. This is the only backward
  compatibility rule, and it is why version 1 can never be redefined as a
  different key.

Decryption checks, in this order: envelope shape (magic, format byte, non-zero
version), key availability for that version, minimum length, GCM tag. A value
that does not authenticate returns `ErrDecrypt`; a value whose version is not in
the keyring returns `ErrMissingKey` with the version number and no key material.
There is no fallback to plaintext, ever.

## 3. Key storage

Keys live in a file outside the database, referenced by
`DOCKYARD_ENCRYPTION_KEY_FILE` (default `./secrets/encryption.key`). The file is
written with mode `0600` inside a `0700` directory, and updated atomically
(temporary file, `fsync`, rename).

Two shapes are accepted:

1. **Single key** — the original format written by `deploy/generate-secrets.sh`:
   32 raw bytes or a base64 value. This loads as a keyring with one key at
   version 1.
2. **Keyring** — JSON:

```json
{
  "format": 1,
  "active": 2,
  "keys": {
    "1": "<base64 32-byte key>",
    "2": "<base64 32-byte key>"
  }
}
```

`active` selects the key used for new ciphertext. Every listed key can decrypt.
`dockyard-keys add` converts a single-key file to a keyring in place when it adds
version 2.

Plaintext keys are never stored in PostgreSQL, never logged, and never included
in a database backup. `scripts/backup.sh` deliberately excludes them.

## 4. Rotation

Routine rotation moves existing records to a new key without downtime. It does
not undo a previous compromise (see section 7).

```bash
export DOCKYARD_ENCRYPTION_KEY_FILE=./secrets/encryption.key
export DATABASE_URL=postgres://...

dockyard-keys status                     # keyring, active version, records per version
dockyard-keys verify                     # decrypt every record, print nothing secret

dockyard-keys add --version 2 --generate # new key, active for new writes
# restart api, worker and proxy so they load the keyring
dockyard-keys rewrite                    # re-encrypt existing rows in bounded pages
dockyard-keys verify                     # every record decrypts with the active key
dockyard-keys retire --version 1 --yes   # only when nothing needs version 1
```

Why the restart sits between `add` and `rewrite`: until the API is restarted it
still encrypts with the previous version. Rewriting first would let the API
write new version-1 records straight after the pass. Restarting first means every
new write is already on the new key.

### Properties

- **Resumable.** Each pass walks the tables in primary-key order in pages of
  `--batch` (default 200). A record already on the active version is skipped. If
  the process dies, run `rewrite` again; nothing is lost and nothing is applied
  twice.
- **Crash safe.** A record is only replaced by a ciphertext that was decrypted
  back and compared in memory first.
- **Concurrency safe.** The update is
  `UPDATE ... SET value_enc=$new WHERE id=$id AND value_enc=$old`. A newer write
  by the API changes `value_enc`, so the compare-and-set matches zero rows and
  the rotation leaves that record alone. The next pass reads the new value.
- **Observable.** `status` prints the count per table per version.
  `platform_settings` records `key_rotation.started_at`, `completed_at`,
  `target_version`, `active_version`, `last_error`.
- **Fail closed.** A record that cannot be decrypted stops the pass with a
  non-zero exit and is reported by id. It is never overwritten and never
  silently skipped.
- **Bounded.** At most `--batch` rows are held in memory per page.

### Retiring a key

`retire` refuses unless (a) the version is not active, (b) the version is in the
keyring, and (c) `RecordsNeedingVersion` returns zero. Keep an offline copy of a
retired key until a restore test has proved the migrated data is usable.

## 5. Recovery from a database backup

The backup contains ciphertext; the key is separate by design.

1. Restore the database with `scripts/restore.sh`.
2. Put the keyring that was in use at backup time on disk.
3. Run `dockyard-keys verify`. It reports the number of records that decrypt,
   or the ids that do not.
4. Start the API with `DOCKYARD_ENCRYPTION_KEY_FILE` pointing at that keyring.

If `verify` reports `no key for ciphertext key version N`, the keyring is from a
different rotation state. Add the missing key with
`dockyard-keys add --version N --key-file <copy>`; do not re-encrypt or delete
anything first.

Verified by `TestRestoredSecretsDecrypt` (integration, opt-in), which reads a
restored database and decrypts every environment secret with the supplied key.

## 6. Recovery from a volume backup

Application volumes hold no Dockyard secrets. A volume backup is restored with
`scripts/volume-restore.sh` and needs no key. If the restored application itself
encrypts data with its own key, that key is the application's responsibility.

## 7. Key compromise, key loss, and what rotation cannot do

**Routine rotation** limits how much future ciphertext a stolen key can read. It
does not change the fact that anyone who already read the plaintext — through
the running API, a memory dump, or a stolen key plus a database copy — has it.

**After a suspected compromise:**

1. Rotate the master key as in section 4 and run `rewrite`.
2. Treat **every** stored secret as disclosed. Rotate the underlying credentials
   (database passwords, provider tokens, third-party API keys) at their source.
   Rotation of the master key alone is not remediation.
3. Review `audit_events` and API logs for the exposure window. Logs never contain
   plaintext, so they show access, not values.

**Key loss:** if every copy of a key version is gone, records at that version are
unreadable. This is not recoverable in software. Dockyard does not generate a
replacement key silently: the API, worker and proxy exit at startup when the
keyring cannot be loaded, and `verify` reports the affected records. Keeping a
second offline copy of the keyring is mandatory for production.

**Retired keys** must be destroyed only after a restore test proves the migrated
rows are usable. Destroying a retired key is irreversible.

## 8. Operational warnings

- Back up the keyring separately from the database, in a different location.
- `dockyard-keys` prints record ids and error text, never plaintext or key bytes.
- The API returns a generic `internal server error` when decryption fails; the
  actionable detail is in the server log only.
- Do not run `rewrite` with a keyring that is missing a version still in use:
  it stops and reports the count.
- Run one `rewrite` at a time. Concurrent passes are safe but pointless.

## 9. Unit and integration coverage

| Behaviour | Test |
|---|---|
| Legacy `nonce‖ciphertext` decrypts as version 1 | `TestLegacyCiphertextDecrypts` |
| New ciphertext names its version | `TestNewCiphertextNamesItsKeyVersion` |
| Unknown version fails with a missing-key error | `TestUnknownKeyVersionRejected` |
| A different key cannot decrypt | `TestCiphertextFromAnotherKeyringFailsSafely` |
| Malformed envelopes are rejected | `TestMalformedCiphertextRejected` |
| Keyring file round trip, mode 0600 | `TestKeyringFileRoundTrip` |
| Single-key file loads as version 1 | `TestLegacyKeyFileLoadsAsVersionOne` |
| A version cannot be silently redefined | `TestKeyVersionCannotBeReplaced` |
| Retiring the active or absent key is refused | `TestRetireGuards` |
| Rotation migrates, resumes, is idempotent, retires | `TestKeyRotationMigratesRecordsAndIsResumable` |
| A concurrent write is not lost | `TestRotationPreservesConcurrentUpdate` |
| Restored database decrypts | `TestRestoredSecretsDecrypt` |
