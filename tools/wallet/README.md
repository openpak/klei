# Optional DST Shop refresh for Harbor

This tool adds a balance refresh to the Switch 1.29.0 and 1.31.0 Shop. Use Python 3.9+
and your own extracted, updated RomFS. The generated file contains game
code. Keep it private and outside the repository.

1. Launch the game online once in Harbor so it creates the update cache.
   Close the game completely.
2. Run these commands from the Klei repository, substituting the RomFS
   directory containing `scripts/` and the Harbor user directory containing
   `nand/`. Keep the tool version you used for removal.

   ```sh
   python3 tools/wallet/build.py /path/to/romfs /path/to/harbor/user
   ```

3. Start the game, sign in and open **Shop**. When the OpenPak server
   advertises wallet support, the Shop requests inventory on entry and
   roughly every 30 seconds while active. It uses the game's inventory
   client. It cannot grant items or submit purchases. Prices also load at
   login. **Log Out** followed by **Play!** refreshes prices and inventory.

To remove, close the game and repeat the command with `--remove`. The tool
checks the original script hash and refuses to replace or delete a different
overlay. It leaves the game archive and package metadata alone. A game or
cache update can remove this file. Remove the overlay before upgrading.
Do not install this through Harbor's LayeredFS mod directory. In testing
even an unchanged copy in LayeredFS stalled during startup.

## Hardware testing

For development only, `--switch` generates an Atmosphère directory tree
in a separate staging directory. This path is unverified on hardware.
Use the normal log-out and sign-in method on a console.

```sh
python3 tools/wallet/build.py /path/to/romfs /path/to/empty-stage --switch
```

## Offline tests

Run `python3 -B -m unittest` and `lua test.lua` in this directory.
