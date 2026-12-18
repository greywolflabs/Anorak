---
title: Mount the Drive
head:
  - tag: title
    content: "Mount the Drive over WebDAV | Anorak"
description: Open the Drive as a network drive over WebDAV on Windows, macOS and Linux.
---

You can open the Drive as a network drive in your file manager, over WebDAV. One address holds everything you can
read:

```text
https://git.example.com/-/drive/
```

In it, `My Drive` is your own Drive, and there's a folder for each user or organization with a repository you own,
collaborate on or reach through a team, holding one folder per repository with that repository's Drive. Any folder in
it can be mounted on its own, such as `https://git.example.com/-/drive/acme/handbook/` for one repository's Drive.
Someone else's public repository isn't listed, but opens when you type its address.

**Mount** on a Drive tab, and on your own Drive in Settings, shows that Drive's address and the whole mount's, ready
to copy.

![The Mount dialog with the handbook Drive's address, the whole mount's and a line for Windows, macOS and Linux](../../../assets/docs-mount.png)

Sign in with your user name and your password. If you use two-factor authentication, make a personal access token in
**Settings → Applications** and use it as the password: **repository: read** lets you read every Drive in the mount,
your own included, and **repository: read and write** lets you change them too. A public-only token shows public
repositories only, and not your own Drive. Use an `https://` address: over plain `http://` the password travels
unencrypted, and Windows and macOS refuse it.

The rclone steps (including `rclone mount`) and GNOME Files' WebDAV client are checked on a test install. The steps
for Windows, macOS, KDE and davfs2 follow those clients' documentation and haven't been tried with Anorak yet.

## Windows

1. In File Explorer, right-click **This PC** and choose **Map network drive**.
2. Pick a drive letter, enter the address in **Folder**, tick **Connect using different credentials** and click
   **Finish**.
3. Sign in with your user name and password or token.

Windows copies files of up to about 50 MB over WebDAV. To raise that, set `FileSizeLimitInBytes` under
`HKEY_LOCAL_MACHINE\SYSTEM\CurrentControlSet\Services\WebClient\Parameters` to `4294967295` (as a DWORD), then
restart the **WebClient** service or the computer. [rclone](https://rclone.org/webdav/) (below) has no such limit and
also mounts a drive letter with `rclone mount anorak: X:`.

## macOS

1. In the Finder, choose **Go → Connect to Server** (⌘K).
2. Enter the address and click **Connect**.
3. Sign in with your user name and password or token; the Keychain can remember it.

## Linux

- **GNOME Files**: **Other Locations → Connect to Server**, address `davs://git.example.com/-/drive/`.
- **KDE Dolphin**: type `webdavs://git.example.com/-/drive/` in the location bar.
- **davfs2**: put `https://git.example.com/-/drive/ <user> <password or token>` in `/etc/davfs2/secrets` (mode 600),
  then `sudo mount -t davfs https://git.example.com/-/drive/ /mnt/anorak`.
- **rclone** (on any system): `rclone config create anorak webdav url=https://git.example.com/-/drive/ vendor=other
  user=<user> pass=$(rclone obscure <password or token>)`, then `rclone lsd anorak:`, `rclone copy` and
  `rclone mount anorak: ~/anorak --vfs-cache-mode writes` (use `full` to seek in videos).

## What to expect

- Saving a file on the mount adds a revision on the Drive tab, by you, as an upload would. Saving over a file keeps
  its history; the size, type and space limits of the Drive apply.
- An archived repository's Drive is read-only, as on the Drive tab.
- Deleting a file or folder in the mount moves it to [Deleted files](/drive/#deleted-files), as on the Drive tab. A file moved
  to another Drive doesn't also stay in the first one's Deleted files.
- The files your system writes for itself (`._*` and `.DS_Store` from macOS, `desktop.ini` and `Thumbs.db` from
  Windows, Office's `~$*` and LibreOffice's `.~lock.*#` files) are kept only for you, in memory, for an hour, and never
  stored. So are new empty folders, until a file is saved in them, and file properties Windows sets.
- When a program opens a file it may lock it. A lock stops other mounts, including yours on another computer, from
  saving that file until it's closed or an hour passes, but not the Drive tab.
- A folder that holds files isn't replaced by moving another folder onto it: delete it first. A move between two
  Drives goes file by file; if one fails (no space left, for example), the files before it have moved and the rest are
  still where they were.
- Folders with more than 10,000 files open on the Drive tab only.
- Locks, empty folders and properties live in the memory of one Anorak process.

## On a share

A Drive [kept on a share](/drive/shares/) mounts the same way, with these differences. A new empty folder is made on
the share right away, not kept in memory. The free space your file manager shows is the share's own, and no space used
is reported, because the share's size is the limit; the limit per file still applies. A lock stops other mounts of the
Drive from saving a file, but not other computers writing to the share directly: if the file changed on the share
since your program opened it, saving is refused (your program says it couldn't save) and the share's version is kept,
so save again under another name or open the file again. While the share doesn't answer, the mount answers with an
error instead of the files.
