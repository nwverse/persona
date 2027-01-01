#!/usr/bin/env python3
"""Verify/sign the embedded catalog, or convert a verified detached signature without a private key."""
import argparse
import base64
import os
import pathlib
import sys
import tempfile

sys.path.insert(0, str(pathlib.Path(__file__).resolve().parent))
import catalog
import index


def _read_bounded(path, limit=catalog.MAX_CATALOG_BYTES):
    """Read at most ``limit + 1`` bytes so an oversized input is rejected without loading it whole."""
    with pathlib.Path(path).open("rb") as handle:
        data = handle.read(limit + 1)
    if len(data) > limit:
        raise ValueError("input exceeds the maximum supported size")
    return data


def _write_verified_atomic(output, encoded):
    """Verify the encoded envelope in memory, then replace the output atomically.

    The target file keeps its previous contents until ``os.replace`` succeeds; any temporary file is
    removed on failure. The replaced file is re-read and verified as the final check.
    """
    catalog.verified_data(encoded)
    target = pathlib.Path(output)
    temporary_path = None
    try:
        with tempfile.NamedTemporaryFile(
            mode="wb",
            dir=target.parent,
            prefix=".sign-index-",
            suffix=".tmp",
            delete=False,
        ) as temporary:
            temporary_path = pathlib.Path(temporary.name)
            temporary.write(encoded)
            temporary.flush()
        os.replace(temporary_path, target)
    except BaseException:
        if temporary_path is not None:
            try:
                temporary_path.unlink()
            except OSError:
                pass
        raise
    catalog.verified(target)


def convert_legacy(source, signature, public_key, output):
    payload = _read_bounded(source, catalog.MAX_CATALOG_BYTES)
    key_line = _read_bounded(public_key, catalog.MAX_CATALOG_BYTES).decode("utf-8").strip()
    if key_line != catalog.APPROVED_PUBLIC_KEY:
        raise ValueError("legacy public key differs from approved key")
    signature_object = catalog.loads(_read_bounded(signature, catalog.MAX_CATALOG_BYTES))
    if not isinstance(signature_object, dict):
        raise ValueError("legacy signature must be a JSON object")
    catalog.verify_signature(payload, signature_object)
    payload_object = catalog.loads(payload)
    if not isinstance(payload_object, dict):
        raise ValueError("catalog payload must be a JSON object")
    body = catalog.validate_payload(payload_object)
    if body.get("signing_key") != key_line:
        raise ValueError("legacy payload signing_key differs from approved key")
    wrapper = catalog.envelope(payload, [signature_object])
    _write_verified_atomic(output, catalog.encode(wrapper))


def sign(payload_path, output, source_commit=None, base_catalog=None):
    payload = _read_bounded(payload_path, catalog.MAX_CATALOG_BYTES)
    payload_object = catalog.loads(payload)
    if not isinstance(payload_object, dict):
        raise ValueError("catalog payload must be a JSON object")
    body = catalog.validate_payload(payload_object)
    generation = catalog.validate_generation(body.get("generation"))
    if source_commit is not None:
        if generation["source_commit"] != index.full_sha(source_commit):
            raise ValueError("payload source differs from trusted signing checkout")
        index.check_source(generation, source_commit, body, base_catalog=base_catalog)
    if body.get("signing_key") != catalog.APPROVED_PUBLIC_KEY:
        raise ValueError("payload signing_key differs from approved key")
    with tempfile.TemporaryDirectory() as directory:
        pem = os.environ.get("EXTENSION_MARKET_SIGNING_KEY", "")
        if not pem.strip():
            raise ValueError("EXTENSION_MARKET_SIGNING_KEY is required; refusing unsigned publication")
        key_file = pathlib.Path(directory) / "key.pem"
        fd = os.open(key_file, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
        with os.fdopen(fd, "w") as file:
            file.write(pem)
        der = catalog.openssl("pkey", "-in", key_file, "-pubout", "-outform", "DER")
        if der != catalog.SPKI_PREFIX + catalog.public_raw(catalog.APPROVED_PUBLIC_KEY):
            raise ValueError("private key does not match approved public key")
        # Sign the exact bytes that passed validation: stage them in a private file so a concurrent
        # replacement of payload_path cannot change what OpenSSL signs (TOCTOU).
        payload_file = pathlib.Path(directory) / "payload.bin"
        fd = os.open(payload_file, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
        with os.fdopen(fd, "wb") as file:
            file.write(payload)
        sig = catalog.openssl("pkeyutl", "-sign", "-inkey", key_file, "-rawin", "-in", payload_file)
        signature = {"alg": "ed25519", "key_id": catalog.key_id(der[len(catalog.SPKI_PREFIX):]),
                     "sig": base64.b64encode(sig).decode("ascii")}
        catalog.verify_signature(payload, signature)
        _write_verified_atomic(output, catalog.encode(catalog.envelope(payload, [signature])))


def check_mirror_advance(current_path, candidate_path, predecessor_path=None):
    """Verify that replacing a legacy mirror's signed catalog with candidate is strictly monotonic.

    Allows two safe cases:
      1. Exact predecessor match (current == predecessor): normal lockstep mirror update.
      2. Catch-up after a prior mirror failure: both current and candidate are validly signed with the
         approved key, candidate is not identical to current, and candidate advances monotonically
         without regressing source_commit ancestry or downloads_updated_at.
    Returns "unchanged" when current and candidate are already byte-identical, or "advance" when
    safe to replace; raises ValueError if replacing current would regress or overwrite a concurrent
    unknown catalog.
    """
    current_raw = _read_bounded(current_path, catalog.MAX_CATALOG_BYTES)
    candidate_raw = _read_bounded(candidate_path, catalog.MAX_CATALOG_BYTES)
    if current_raw == candidate_raw:
        return "unchanged"
    current_payload, current_body = catalog.verified_data(current_raw)
    candidate_payload, candidate_body = catalog.verified_data(candidate_raw)
    if current_payload == candidate_payload:
        return "unchanged"
    candidate_gen = catalog.validate_generation(candidate_body.get("generation"))
    if predecessor_path is not None:
        predecessor_raw = _read_bounded(predecessor_path, catalog.MAX_CATALOG_BYTES)
        predecessor_payload, _ = catalog.verified_data(predecessor_raw)
        if current_payload == predecessor_payload:
            if candidate_gen["base_catalog_hash"] != catalog.payload_hash(predecessor_payload):
                raise ValueError("candidate base_catalog_hash does not match signed predecessor")
            return "advance"
    # Catch-up path: current must be a validly signed earlier generation.
    # - When both generations belong to the monorepo (nwverse/persona), verify source_commit ancestry
    #   in the trusted monorepo history and non-regressing downloads_updated_at.
    # - When current came from the retired standalone distribution repository (nwverse/persona-extensions)
    #   and candidate is a newer monorepo (nwverse/persona) generation, current's source_commit lives in
    #   the legacy repository and cannot exist in monorepo git history; accept the cross-repository
    #   cutover catch-up as long as candidate is signed from SOURCE_REPOSITORY and downloads_updated_at
    #   does not regress.
    current_gen = current_body.get("generation")
    if current_gen is not None:
        current_gen = catalog.validate_generation(current_gen)
        cur_repo = current_gen["repository"]
        cand_repo = candidate_gen["repository"]
        cur_sha = current_gen["source_commit"]
        cand_sha = candidate_gen["source_commit"]
        # Always enforce non-regressing downloads_updated_at when both carry it.
        cur_ts = current_body.get("downloads_updated_at")
        cand_ts = candidate_body.get("downloads_updated_at")
        if cur_ts and cand_ts and _parse_rfc3339(cand_ts) < _parse_rfc3339(cur_ts):
            raise ValueError("candidate downloads_updated_at predates legacy mirror")
        if cur_repo == catalog.DISTRIBUTION_REPOSITORY and cand_repo == catalog.SOURCE_REPOSITORY:
            # Valid cross-repository catch-up from retired standalone distribution generation to monorepo.
            return "advance"
        if cur_repo != cand_repo:
            raise ValueError(
                "legacy mirror generation repository cannot transition to candidate; refusing to overwrite"
            )
        if cur_sha != cand_sha:
            # Verify cur_sha is an ancestor of cand_sha in the trusted monorepo history; a concurrent
            # commit on another branch or a newer commit in the legacy repo fails closed.
            try:
                index.git("merge-base", "--is-ancestor", cur_sha, cand_sha)
            except ValueError:
                raise ValueError(
                    "legacy mirror source_commit is not an ancestor of candidate; refusing to overwrite"
                ) from None
        if cur_sha == cand_sha and cur_ts and cand_ts and _parse_rfc3339(cand_ts) == _parse_rfc3339(cur_ts):
            # Same commit and same timestamp but different payload without matching predecessor hash:
            # only allow if candidate directly chains from current.
            if candidate_gen["base_catalog_hash"] != catalog.payload_hash(current_payload):
                raise ValueError("legacy mirror diverges at the same source_commit; refusing to overwrite")
    return "advance"


def _parse_rfc3339(value):
    import datetime
    catalog.validate_downloads_timestamp(value)
    text = value[:-1] + "+00:00" if value.endswith("Z") else value
    return datetime.datetime.fromisoformat(text)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    commands = parser.add_subparsers(dest="command", required=True)
    verify = commands.add_parser("verify")
    verify.add_argument("--catalog", default=catalog.CATALOG)
    convert = commands.add_parser("convert-legacy")
    convert.add_argument("--catalog", default=catalog.CATALOG)
    convert.add_argument("--signature", default=str(catalog.CATALOG) + ".sig")
    convert.add_argument("--public-key", default=catalog.ROOT / "market.pub")
    convert.add_argument("--output", default=catalog.CATALOG)
    signing = commands.add_parser("sign")
    signing.add_argument("--payload", required=True)
    signing.add_argument("--output", required=True)
    signing.add_argument("--source-commit", required=True, help="Trusted Actions checkout SHA, not artifact metadata")
    signing.add_argument("--base-catalog", help="Verified signed predecessor catalog; required for monorepo trees without a tracked index")
    mirror = commands.add_parser("check-mirror-advance")
    mirror.add_argument("--current", required=True, help="Current signed catalog on the legacy mirror branch")
    mirror.add_argument("--candidate", required=True, help="Newly signed catalog to mirror")
    mirror.add_argument("--predecessor", help="Primary branch predecessor catalog that candidate was signed against")
    args = parser.parse_args()
    if args.command == "verify":
        catalog.verified(args.catalog)
    elif args.command == "convert-legacy":
        convert_legacy(args.catalog, args.signature, args.public_key, args.output)
    elif args.command == "check-mirror-advance":
        verdict = check_mirror_advance(args.current, args.candidate, args.predecessor)
        print("mirror: " + verdict)
        return
    else:
        sign(args.payload, args.output, args.source_commit, args.base_catalog)
    print("catalog: verified approved key " + catalog.APPROVED_KEY_ID)


if __name__ == "__main__":
    try:
        main()
    except (ValueError, OSError, TypeError, KeyError) as error:
        sys.exit("catalog: failed: " + str(error))
