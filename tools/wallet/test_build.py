import hashlib
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

import build


class OverlayTest(unittest.TestCase):
    def test_round_trip(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            original = root / build.SCRIPT
            original.parent.mkdir(parents=True)
            data = b"local res = json.decode(result)\nreturn PurchasePackScreen\n"
            original.write_bytes(data)
            with self.assertRaises(ValueError):
                build.build(root, root)
            with patch.object(build, "SHA", hashlib.sha256(data).hexdigest()):
                with self.assertRaises(ValueError):
                    build.build(root, root)
                folder = root / build.CACHE
                folder.mkdir(parents=True)
                (folder / "package_metadata.json").write_text("{}")
                dest = build.build(root, root)
                self.assertEqual(dest, build.build(root, root))
                self.assertIn(b"StartGetAllItems", dest.read_bytes())
                build.build(root, root, remove=True)
                self.assertFalse(dest.exists())
                dest.write_bytes(b"unrelated mod")
                for remove in (True, False):
                    with self.assertRaises(FileExistsError):
                        build.build(root, root, remove)
                self.assertEqual(dest.read_bytes(), b"unrelated mod")
                staged = build.build(root, root / "stage", switch=True)
                self.assertIn("010090100E334000", staged.parts)
                self.assertIn(b"res.OpenPakWallet == true", staged.read_bytes())
                self.assertEqual(original.read_bytes(), data)
                # Newer Galette build cache (e.g. v1.31.0) is preferred over older build folders.
                newer = root / build.GALETTE / "999999999/good"
                newer.mkdir(parents=True)
                (newer / "package_metadata.json").write_text("{}")
                dest_new = build.build(root, root)
                self.assertIn("999999999", dest_new.parts)
                build.build(root, root, remove=True)
                self.assertFalse(dest_new.exists())
