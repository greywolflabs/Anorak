---
title: Keep a Drive on a share
head:
  - tag: title
    content: "Keep a Drive on a Samba or NFS share | Anorak"
description: Keep a repository's Drive, or your own, on a Samba share or an NFS folder on your network, with the real file names.
---

A repository's Drive, or [your own](/drive/more/#your-own-drive), can keep its files on a **share** on your network,
such as a folder on a NAS, instead of on the Anorak server. The Drive tab then shows what is on the share, with the
real file names. A file someone copies onto the share from another computer is there the next time the page loads.
Uploads, new docs, the [mount](/drive/mount/) and [agents](/drive/agents/) read and write the share too.

There are two kinds of share:

- **A Samba share**: a shared folder on a NAS or another computer (Windows file sharing, SMB). Anorak talks to it
  itself, the same way on Linux, macOS and Windows (WSL2), with no root and nothing to install. Repository admins
  connect their repository's Drive, and you connect your own Drive.
- **A folder on the server**: for NFS, or any share the server already mounts. A site admin mounts the share on the
  server with the system's own tools, then picks the folder. Only site admins see this choice, because a folder path
  can point anywhere on the server's disk.

A Drive that already has files can move to a share: Anorak copies them there (see
[Connect a Drive that has files](#connect-a-drive-that-has-files)). It can move back to the server the same way.

## Connect a Drive

On the Drive tab, click **Storage** (only people who can change it see it: the repository's admins, and you on your
own Drive under **Settings → AI → Drive**). Pick where the files live:

![The Storage form with A Samba share picked: the address, the folder in the share, the user name and password, and the green line of a test that reached the share](../../../assets/docs-shares-storage.png)

- **A Samba share**: the **Address** as `smb://nas.lan/team-docs` or `\\nas.lan\team-docs`, an optional **Folder in
  the share**, and a **User name** and **Password** (leave both empty for a guest share). The password is kept
  encrypted and never shown again. Everyone who can read the Drive reads the share through this login, so give it
  a login that can reach only that folder.
- **A folder on the server**: the folder's full path, such as `/mnt/nas/team-docs`. Mount the share there first (see
  [NFS](#nfs)), and let the user Anorak runs as read and write it.

Anorak tests the settings as soon as you stop typing: it logs in, lists the folder, reads the free space, and makes and
removes a small `.anorak-test-` file. It never opens, changes or removes a file that was there. The line under the
fields says what it found, such as "Reached smb://nas.lan/team-docs/webapp: 41 files and 1 folder, 1.8 TiB free, can
write". **Connect** works only for the exact settings a test just passed; **Test again** runs it once more.

Once connected, the line under the toolbar says where the files live, when Anorak last reached the share and how much
space is free on it:

![The Drive tab on a Samba share: the line under the toolbar, files added and changed on the share with their tags, and the footer](../../../assets/docs-shares-tab.png)

To use another share, [switch the Drive back to **This server**](#switch-back-to-this-server) first. The address
can't change, but **Update login**
saves a new user name or password after a test of it passes; the person who saves it becomes the one whose access
[pipelines started by the Drive](/drive/agents/#start-pipelines) run with. **Check now** reads the share again right
away.

## Connect a Drive that has files

When the Drive already has files, the form says how many and what they take, and that they are copied onto the share.
Deleted files count too: they move with the Drive, with their kept versions, and **Restore** later puts one on the
share. The test also looks for names the share already has, and says what Anorak's copies are saved as:

![The Storage form for a Drive with 12 files: the yellow box naming the two names already on the share and Anorak's copies' names, and the choice of what happens to the files on this server after the copy](../../../assets/docs-shares-copy-form.png)

**The share's files are never changed or removed.** When a name is taken, Anorak's copy is saved as
`budget (from Anorak).xlsx`, then `budget (from Anorak 2).xlsx` and so on. A name that differs only by upper and lower
case, or only in how its accents are stored, counts as taken, so the Drive never ends up with two names it can't tell
apart.

Under **After the copy, the N files on this server**, pick:

- **Keep them as a backup** (the default): they are hidden from the Drive tab, and stay on the server until you delete
  them. Storage then says "12 files (559 KiB) from before the switch are kept on this server · **Delete them**"; that
  asks once, naming the size, and removes them and their earlier versions. Deleted files keep their versions either
  way.
- **Delete them, and their earlier versions, once every file is on the share**: Anorak reads every file back from the
  share first. Nothing is deleted if the copy fails or is cancelled. History still lists the earlier versions, without
  View or Restore.

**Connect and copy N files** starts the copy in the background. Meanwhile the Drive keeps showing the files from the
server, and it is read-only:

![The Drive tab while its files are copied: the blue banner with 7 of 12 files and the progress bar, and the toolbar's buttons turned off](../../../assets/docs-shares-copying.png)

You can open and download files. **Upload**, **New doc**, **New folder**, **Mount**, **Storage**, edits, the mount's
and agents' writes wait until the copy is done; agents are told "This Drive is being copied to its share. Writes wait
until it finishes." The banner follows the copy, and the page reloads once it is done. The copy goes on after a
restart of Anorak. Once every file is on the share and read back, the Drive switches over in one step and shows the
share, with the files that were already there.

## Switch back to This server

Pick **This server** in Storage. The form says the files on the share are copied into Anorak, and the Drive is
read-only until the copy is done; **Switch back to This server** starts it. The share is left as it is. Anorak first
reads the whole share, so files added there since the last check come back too. Two more notes may show:

- Empty folders on the share aren't copied, because a Drive on this server can't hold them.
- When the files take more than the Drive's limit on this server, the form warns first, such as "This Drive will be
  over its 10 GiB limit (12.4 GiB)". The copy still runs; afterwards uploads are refused until space is freed.

The files' History keeps the versions Anorak had. A file kept as a backup from the switch onto the share comes back
with its earlier versions.

## If a copy stops

A file that keeps failing (three tries) doesn't stop the others; a share that stops answering, a refused login or a
full share stops the copy at once. The Drive tab then says "Copy stopped: 2 files couldn't be copied" with the first
reason, and the people who can change Storage get two buttons:

- **Try again** goes on where the copy stopped, with the files that failed.
- **Cancel** leaves the Drive as it was before the copy: on this server when it was going onto the share, or on the
  share when it was coming back. Files already written to the share stay there, and the Drive tab says so once:
  "5 files were already copied onto the share and are left there."

While a copy runs or is stopped, Storage can't change: cancel the copy first.

## What's different on a share

| | On a share |
|---|---|
| Drive tab, mount, agents | The same as on the server. They read and write the share. A file added from another computer is there on the next page load, tagged **added on the share**; a file changed there is tagged **changed on the share**. The tag goes once someone opens the file. **By** says **on the share** for a change made there. |
| Search inside files | A check every 5 minutes (`SHARE_CHECK_INTERVAL`) picks up new and changed files. File names show up right away. |
| History | Kept for changes made through Anorak (upload, edit, agents), in Anorak's own store. A change made directly on the share has no earlier version: History shows **Changed on the share**, without View or Restore. |
| Rename or move on the share | Shows as a new file. Its Anorak history and links to it don't follow. |
| Deleted files | Deletes made through Anorak land there as on the server. A file deleted on the share lands there too, as **deleted on the share**, when Anorak kept a version of it, and Restore puts it back on the share. Otherwise it's gone. |
| Folders | Empty folders on the share show in the Drive. **New folder** makes the folder on the share right away. Folders show no file count, as files can be added there from another computer any time. **Delete** reads the folder and the folders in it first, then says how many files go. A file or folder added on the share after that stays there, or, once Anorak has read the file, Delete asks you to open it again and count anew. In a folder with more than `SHARE_MAX_FILES` files, only the ones Anorak read go, and it says so. |
| Limits | The Drive's space limit doesn't apply, because the share's free space is the limit. The per-upload limit still applies. |
| `anorak dump` | Skips the files of Drives on shares. Back up the share where it lives. |
| Linux, macOS, Windows (WSL2) | Samba is built in and the same everywhere. A folder on the server is mounted by the admin with each system's own tools. |

### Skipped items

Names with accents show like the rest, however the share stores them: macOS writes `é` as an `e` plus an accent mark,
and Windows and Linux as one character. The Drive shows and links them one way, and Anorak keeps the share's own name
when it reads or writes the file. A new file or folder made from Anorak gets the one-character form.

Some names on a share can't be in a Drive: links, devices and other special files, names that aren't valid text, paths
longer than the Drive allows, and a second name that differs from another only by upper and lower case, or only in how
its accents are stored (a Drive's paths ignore both; NFS doesn't). The files your system writes for itself (`.DS_Store`, `Thumbs.db`, `desktop.ini`, Office's
`~$*` files) are left out without a word. The Drive tab's footer says how many items aren't shown, such as "2 items on
the share aren't shown"; click it for each path and why. The Storage form lists them too. Above 100,000 files
(`SHARE_MAX_FILES`), the background check reads the first ones by path, and the Storage form says only those are
searched.

## When the share doesn't answer

When Anorak can't reach the share, the Drive tab says so in red, with the reason in plain words, such as "the
connection timed out", and when it last tried:

![The Drive tab while its share can't be reached: the red banner with Try again, and the empty list](../../../assets/docs-shares-unreachable.png)

Nothing is lost: the files are on the share, and they show again once it answers. Meanwhile **New folder**, **New doc**
and **Upload** are off, search still finds files as of the last check, and agents that need the Drive are told it is
unreachable. **Try again** reads the share now. A wrong password looks the same but says "the share refused the
login", and the people who can change Storage get **Update login** instead.

## Let Drives use shares

A site admin turns each kind on or off in **Site Administration → Configuration → Settings → Drive**, box **Drives on
shares**: **Let Drives use a Samba share** and **Let site admins pick a folder on the server**, both on by default.
Turning one off keeps the Drives already connected working, but nobody can connect a new one.

Share addresses follow `ALLOWED_HOST_LIST` in `[security]`, like outside sources: an address on your own network needs
its IP listed there, and under `EGRESS_MODE = strict` with the Samba port, for example:

```ini
[security]
ALLOWED_HOST_LIST = 192.168.1.20:445
```

### NFS

Mount the NFS export on the server, then pick the mounted folder as **A folder on the server**. The user Anorak runs as
(`anorak` with the install script, or your own account in [account mode](/install-and-upgrade/#running-as-your-account))
needs to read and write there. When Anorak runs in a VM or a container, the folder must be there at that path: mount
the share inside the VM, or bind-mount the host's folder into the container. The form names the machine Anorak runs on
and the account it runs as.

- **Linux**: add a line to `/etc/fstab` and mount it:

  ```text
  nas.lan:/volume1/team-docs  /mnt/nas/team-docs  nfs  defaults,_netdev  0  0
  ```

  then `sudo mkdir -p /mnt/nas/team-docs && sudo mount /mnt/nas/team-docs`.
- **macOS**: `sudo mkdir -p /Volumes/team-docs && sudo mount_nfs -o resvport nas.lan:/volume1/team-docs /Volumes/team-docs`
  (add it to `/etc/auto_master` and an `auto_nfs` map to mount it at boot).
- **Windows (WSL2)**: mount it inside the WSL2 distro Anorak runs in, as on Linux (`sudo apt install nfs-common`
  first), not as a Windows drive letter.

A folder on the server can't be inside Anorak's own data, its repositories or a system folder.

### Locks and other computers

When a program locks a file on the [mount](/drive/mount/), the lock stops other mounts of the Drive from saving it, but
not other computers writing to the share directly. Anorak checks a file's version before it writes, so a change made
on the share in the meantime is never overwritten unseen: the save is refused, and the share's version is kept.
