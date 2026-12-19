"""Generate a private Shop overlay from the player's own DST Switch 1.29.0 / 1.31.0 RomFS."""
import argparse
import hashlib
from pathlib import Path

SCRIPT = Path("scripts/screens/redux/purchasepackscreen.lua")
GALETTE = Path("nand/user/save/cache/0000000000000000/galette")
CACHE = GALETTE / "740510032/good"
SHA = "a05a59cdcc081892efb7331e6b8497e306237b9c7026034062630c7a9216ef39"


def find_cache(output):
    galette = output / GALETTE
    if galette.is_dir():
        candidates = [
            p / "good"
            for p in galette.iterdir()
            if p.is_dir() and p.name.isdigit() and (p / "good/package_metadata.json").is_file()
        ]
        if candidates:
            candidates.sort(key=lambda p: int(p.parent.name))
            return candidates[-1]
    return output / CACHE


def build(root, output, remove=False, switch=False):
    original = (root / SCRIPT).read_bytes()
    if hashlib.sha256(original).hexdigest() != SHA:
        raise ValueError("Unsupported DST script. Expected the original Switch 1.29.0 or 1.31.0 RomFS.")
    patch = Path(__file__).with_name("refresh.lua").read_bytes()
    prefix, end, suffix = original.rpartition(b"return PurchasePackScreen")
    if not end or suffix.strip():
        raise ValueError("Unexpected shop script layout")
    marker = b"local res = json.decode(result)"
    if prefix.count(marker) != 1:
        raise ValueError("Unexpected Shop clock callback")
    prefix = prefix.replace(marker, marker + b"\n                self.openpak_wallet = res.OpenPakWallet == true")
    folder = output / "atmosphere/contents/010090100E334000/romfs" if switch else find_cache(output)
    if not switch and not (folder / "package_metadata.json").is_file():
        raise ValueError("No compatible Harbor cache found. Launch DST online once first.")
    path = folder / SCRIPT
    if not path.resolve().is_relative_to(output.resolve()) or path.is_symlink():
        raise ValueError("Unexpected link in the output path")
    data = prefix + patch + b"\n" + end + suffix
    if path.exists():
        if path.read_bytes() != data:
            raise FileExistsError(f"Refusing to overwrite an existing overlay at {path}")
        if remove:
            path.unlink()
    elif not remove:
        path.parent.mkdir(parents=True, exist_ok=True)
        with path.open("xb") as dest:
            dest.write(data)
    return path


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("romfs", type=Path)
    parser.add_argument("output", type=Path)
    parser.add_argument("--switch", action="store_true", help="Stage an untested Switch LayeredFS tree instead of a Harbor cache file")
    parser.add_argument("--remove", action="store_true", help="Remove only this exact overlay")
    args = parser.parse_args()
    print(build(args.romfs, args.output, args.remove, args.switch))
