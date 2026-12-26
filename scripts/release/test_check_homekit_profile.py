"""The stored profile must allow HomeKit before the archive when app.homekit is on; off, no profile is read."""
import plistlib
from pathlib import Path
import subprocess
import sys
import unittest
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parent))
import check_homekit_profile as check  # noqa: E402

BID = 'com.example.persona'
PATHS = ['/profiles/profile-1.mobileprovision', '/profiles/profile-4.mobileprovision']


def stored(bundle_id, name, **entitlements):
    return {'Name': name, 'Entitlements': {'application-identifier': 'TEAM.' + bundle_id, **entitlements}}


class HomeKitProfileTests(unittest.TestCase):
    def problem(self, app, switch=True, names=None):
        """profile-1 is the share extension's, profile-4 is `app`; decoded as `security cms -D` would."""
        files = dict(zip(PATHS, (stored(BID + '.share', 'Persona Share App Store'), app)))

        def run(argv, **_):
            self.assertEqual(argv[:4], ['security', 'cms', '-D', '-i'])
            return subprocess.CompletedProcess(argv, 0, plistlib.dumps(files[argv[4]]), b'')

        cfg = {'app': {'bundle_id': BID, 'homekit': switch}, 'app_store': {'provisioning_profiles': names or {}}}
        with patch.object(check.subprocess, 'run', side_effect=run) as self.run_security:
            return check.problem(cfg, PATHS)

    def test_off_reads_no_profile(self):
        for switch in (False, None, 'true'):
            with self.subTest(switch=switch):
                self.assertEqual(self.problem(stored(BID, 'Persona App Store'), switch), '')
                self.run_security.assert_not_called()

    def test_a_profile_with_homekit_passes(self):
        self.assertEqual(self.problem(stored(BID, 'Persona App Store', **{check.HOMEKIT: True})), '')
        self.assertEqual(self.problem(stored(BID, 'Existing', **{check.HOMEKIT: True}), names={BID: 'Existing'}), '')

    def test_a_stale_profile_names_the_secret_to_replace(self):
        for extra in ({}, {check.HOMEKIT: False}):
            with self.subTest(extra=extra):
                why = self.problem(stored(BID, 'Persona App Store', **extra))
                self.assertIn('replace the secret PERSONA_APPLE_PROFILE_4_BASE64', why)
                self.assertIn('替换密钥 PERSONA_APPLE_PROFILE_4_BASE64', why)
                self.assertNotIn('PROFILE_1', why)
                self.assertNotIn('TEAM', why)

    def test_a_missing_app_profile_is_reported(self):
        for other in (stored(BID + '.notify', 'Persona Notify App Store'), stored(BID, 'Another name')):
            self.assertIn('none of the stored profiles', self.problem(other))

    def test_an_unreadable_profile_names_only_its_secret(self):
        failure = subprocess.CalledProcessError(1, 'security', b'private', b'private')
        with patch.object(check.subprocess, 'run', side_effect=failure), self.assertRaises(SystemExit) as stop:
            check.problem({'app': {'bundle_id': BID, 'homekit': True}}, PATHS)
        self.assertEqual(stop.exception.code, 'cannot read the provisioning profile of PERSONA_APPLE_PROFILE_1_BASE64')


if __name__ == '__main__':
    unittest.main()
