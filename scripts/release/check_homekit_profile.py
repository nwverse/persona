#!/usr/bin/env python3
"""Stops a release with app.homekit on when the stored App Store profile of the iPhone app does not allow HomeKit.

    python3 scripts/release/check_homekit_profile.py <profile-1.mobileprovision> ...

release-pr.yml signs with the profiles kept in the persona-release secrets, while asc_signing.py --check only sees the
account's: a stored copy from before HomeKit was turned on would fail at the export, after the archive
(docs/operations/release.md "HomeKit"). Reads the files only, never the account. profile-<n>.mobileprovision is the
secret PERSONA_APPLE_PROFILE_<n>_BASE64; only names are printed, never what a profile holds. With app.homekit off it
reads nothing.
"""
import os
import plistlib
import re
import subprocess
import sys

sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
import persona_config  # noqa: E402

HOMEKIT = persona_config.OPT_IN["app.homekit"]


def secret(path: str) -> str:
    number = re.fullmatch(r"profile-(\d+)\.mobileprovision", os.path.basename(path))
    return f"PERSONA_APPLE_PROFILE_{number[1]}_BASE64" if number else os.path.basename(path)


def read(path: str) -> dict:
    try:
        out = subprocess.run(["security", "cms", "-D", "-i", path], capture_output=True, check=True).stdout
        return plistlib.loads(out)
    except (OSError, subprocess.CalledProcessError, plistlib.InvalidFileException, ValueError):
        sys.exit(f"cannot read the provisioning profile of {secret(path)}")


def is_for(profile: dict, bundle_id: str, name: str) -> bool:
    # application-identifier is <prefix>.<bundle id>; the export picks the profile by its name.
    identifier = profile.get("Entitlements", {}).get("application-identifier", "")
    return identifier.partition(".")[2] == bundle_id and profile.get("Name") == name


def problem(cfg: dict, paths: list) -> str:
    """Why these profiles can't sign the app with HomeKit; empty when they can, or when app.homekit is off."""
    if not persona_config.opted_in(cfg, "app.homekit"):
        return ""
    bundle_id = persona_config.get(cfg, "app.bundle_id", "")
    name = persona_config.provisioning_profiles(cfg)[bundle_id]
    found = [(path, profile) for path, profile in ((path, read(path)) for path in paths)
             if is_for(profile, bundle_id, name)]
    if not found:
        return (f'app.homekit is on, but none of the stored profiles is the app\'s "{name}". '
                "Store it in its PERSONA_APPLE_PROFILE_<n>_BASE64 secret.\n"
                f'app.homekit 已打开，但保存的描述文件里没有主 App 的 "{name}"。'
                "请把它存入对应的 PERSONA_APPLE_PROFILE_<n>_BASE64 密钥。")
    stale = ", ".join(secret(path) for path, profile in found if profile["Entitlements"].get(HOMEKIT) is not True)
    if not stale:
        return ""
    return (f'app.homekit is on, but the stored profile "{name}" does not allow HomeKit. Rebuild it after turning '
            f"HomeKit on for the App ID, then replace the secret {stale} (docs/operations/release.md \"HomeKit\").\n"
            f'app.homekit 已打开，但保存的描述文件 "{name}" 不含 HomeKit。请先给 App ID 开通 HomeKit 并重建描述文件，'
            f"再替换密钥 {stale}（见 docs/operations/release.md 的 \"HomeKit\" 一节）。")


def main():
    why = problem(persona_config.load(), sys.argv[1:])
    if why:
        sys.exit(why)


if __name__ == "__main__":
    main()
