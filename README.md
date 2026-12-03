# techo5-games

A [TECHO5](https://github.com/HuskerMinion/techo5) add-on that plays old games full screen on an Echo
Show. It runs [RetroArch](https://www.retroarch.com/) and draws an on-screen gamepad over it, so you
can play by touch, with a Bluetooth controller, or with a Bluetooth keyboard.

**This is a preview.** It works, but it is early, and it is listed in the catalog as "Games (preview)".
Expect rough edges, and please report them as issues.

No games are included. Bring your own (homebrew games are a good start).

## Systems

| System | Files | Notes |
|---|---|---|
| Commodore 64 | `.d64` `.t64` `.prg` `.crt` `.tap` and more | VICE x64sc. Has its own on-screen keyboard (Select) |
| Nintendo (NES) | `.nes` `.fds` | FCEUmm |
| Game Boy, Game Boy Color | `.gb` `.gbc` | Gambatte |
| Game Boy Advance | `.gba` | mGBA |
| Nintendo 64 | `.z64` `.n64` `.v64` | Mupen64Plus-Next. Needs the Show 8 2nd gen's GPU |

A `.zip` with one game inside works too.

## Devices

It needs TECHO5 v1.6.61 or later: it uses the add-on API's panel handoff, multi-touch, Bluetooth
controllers and keyboards that TECHO5 lends to the add-on holding the screen, and a memory-only scratch
folder.

Tried so far:

- **Echo Show 8 2nd gen**: Commodore 64 and Nintendo 64 games, by touch, with a controller and with a
  keyboard.
- **Echo Show 5 2nd gen**: RetroArch's menu with a keyboard. Its graphics are drawn without a GPU, so
  keep to the older systems there.

Bluetooth game pads on the Show 5 and the Show 8 1st gen need that device's boot image from a TECHO5
release that has the pad drivers in it; see TECHO5's docs/install.md, "Updating the boot image".

## Install

From the device's setup page: **System > Add-ons > Games (preview) > Install**.

On its first start the add-on downloads and sets up RetroArch and the emulators (about 450 MB on the
device), which takes a few minutes. While it plays it uses up to about 400 MB of memory.

## Adding games

1. On the device, open the **Add-ons** tab, then **Games**, and tap **Add games**. The page shows an
   address and a 4-digit code. Uploads stay open for 15 minutes.
2. On a phone or computer on the same network, open that address and enter the code.
3. Choose files and upload. Each game goes into its system's folder. The page lists the games on the
   device, with **Remove** beside each.

Uploads stop when 300 MB would be left on the device, so TECHO5 always has room. A zipped game bigger
than 16 MB is unpacked when it is uploaded.

In RetroArch, open a game with **Load Content > Start Directory**: the games are in folders by system.

## Playing

Tap **Play** on the add-on's tile page. Getting back to TECHO5 always works: swipe down from the top
edge, hold both volume buttons for 5 seconds, or say the wake word.

**On-screen controls.** A D-pad, A, B, X, Y, L, R, Start, Select and a Menu button, with several
fingers at once. They hide by themselves while a Bluetooth controller is connected, and touches then
press nothing. **Hide on-screen controls** on the tile page turns them off for good (and **Show**
brings them back).

**Bluetooth controllers.** Pair one on the device first (TECHO5's Bluetooth pairing). Tested with an
8BitDo Pro 2 in its A (Android) mode, where it acts as a PlayStation 4 pad.

**Bluetooth keyboards.** They work in RetroArch's menu (arrows, Enter, Backspace, F1 for the menu). On
the Commodore 64 the arrow keys are the joystick and **Right Ctrl** is fire; every other key is the
C64's, F1 to F8 included, and **F12** opens RetroArch's menu there.

Sound goes through TECHO5, so the device's volume and quiet hours apply.

## Home Assistant and voice

The add-on adds **Games Showing** to the device in Home Assistant: whether the games hold the screen.

Its commands (TECHO5's `esphome.<device>_addon_command` action, `addon: techo5-games`):

| Command | Does |
|---|---|
| `open` | opens the games |
| `back` | opens or closes RetroArch's menu |
| `close` | closes the games |

## Storage

Saves and save states are kept on the device. RetroArch's caches, screenshots and unpacked games go in
the add-on's memory-only folder, not on the device's flash.

## Licenses

The add-on is MIT licensed (see LICENSE). RetroArch and the NES, Game Boy and Game Boy Advance
emulators come from Alpine Linux's packages, under their own licenses. The Commodore 64 (VICE) and
Nintendo 64 (Mupen64Plus-Next) emulators are built from source by this repository's release workflow
(`cores/build.sh`, pinned commits) and are GPL; each release carries their source beside them.
