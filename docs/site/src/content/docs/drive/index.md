---
title: Drive
head:
  - tag: title
    content: "Drive: docs and files beside your Git repository | Anorak"
description: A repository's files kept outside Git, with history, and a Drive of your own. Upload, write, link and restore files and docs.
---

Every repository has a **Drive** tab, right after **Code**. It keeps any of the repository's files outside Git: guides,
runbooks, PDFs, Office files, screenshots, music and video. Changing a file in the Drive needs no commit, and each file keeps its own
history. The Drive replaces the wiki (see [The Drive and the wiki](/drive/more/#the-drive-and-the-wiki)). You also have a Drive of
your own, outside any repository (see [Your own Drive](/drive/more/#your-own-drive)).

Anyone who can read the repository's code can read its Drive. Anyone who can write its code can add, change, move and
delete files there. A deleted file waits in [Deleted files](#deleted-files) for 30 days, so it can be restored. An
archived repository's Drive is read-only.

## Upload files

Drop files anywhere on the Drive page, or click **Upload** and pick them. You can upload several at once. They go into
the folder you're in. To put more files somewhere else, change **Folder** in the upload panel and click **Add files**
(or drop them); a folder that doesn't exist yet, such as `guides/onboarding/`, is created.

![The Drive list of a folder with a spreadsheet, a video and an audio file, and the upload panel showing an added file, one in progress, a name clash and a file over the size limit](../../../assets/docs-list.png)

The panel shows each file's progress and result:

- A file larger than the limit per file is refused before it's sent.
- When a file with the same name is already there, choose **Replace** to add your file as its new revision, or
  **Skip**.
- Anything else the server refuses, such as a type a site administrator left out, shows its reason next to the file.

The Drive takes any file up to 1 GiB. Its type is read from its content, not its name: Word, Excel and PowerPoint
files (also the older `.doc`, `.xls` and `.ppt`, and OpenDocument files), audio, video and archives get their own icon
and name in the list. A repository's Drive holds 10 GiB, counting the revisions kept. The line under the list shows how
much is used. A site administrator can change these limits for the whole site, for one repository or for one person's own Drive, and
can limit the Drive to some types (see [Drive storage](/install-and-upgrade/#drive-storage)). A Drive can also keep its
files on a Samba or NFS share on your network, where the share's free space is the limit (see
[Keep a Drive on a share](/drive/shares/)).

## Folders

Folders come first in the list, then files with their size, last change and who made it. A folder exists while a
file is in it: **New folder** opens an empty folder, which stays once you upload a file or write a doc there. A file
and a folder can't have the same name.

**Folder actions** renames or moves the folder you're in, with everything in it, or deletes it with all its files,
which go to [Deleted files](#deleted-files) together.

## Open a file

Click a file to open it. Markdown is shown formatted, PDFs open in the page, PNG, JPEG, GIF and WebP images show as
images and text as text. Audio (MP3, AAC, M4A, Ogg, FLAC, WAV) and video (MP4, WebM, MOV, Ogg) play in your browser's own
player, and you can skip to any point. Whether a file plays depends on your browser and the codec inside it; when it
can't, the page says so. Everything else, such as Office files, archives, other images, and web pages or SVG drawings
people upload, isn't shown in the page: **Download** gives you the file, as it does for every file. Nothing in a
downloaded file runs in Anorak.

Links between Markdown docs work like links between files: in `guides/setup.md`, `[intro](../intro.md)` opens
`intro.md` at the top, and `![flow](flow.png)` shows the image from the same folder. A link that starts with `/` starts
at the top of the Drive. A link to a doc nobody has written yet opens an empty page with **Create this doc**.

## Write and edit

**New doc** opens the editor for a Markdown doc in the current folder. Give it a path such as
`onboarding/first-day.md`; a name without an extension gets `.md`. **Edit** on a Markdown or text file opens it in the
same editor, with **Preview** for Markdown. Each save that changes the text adds a new revision.

If someone else saved the doc after you opened it, saving doesn't overwrite their work. The editor comes back with
your text and a warning. **Open their version** shows what they saved, and **Save mine anyway** saves yours as the
newest revision. Theirs stays in the history. If someone deleted the doc while you were editing, the editor keeps your
text so you can save it as a new doc.

![The editor with a warning that someone else saved the doc first](../../../assets/docs-conflict.png)

## History and restore

**History** lists a file's kept revisions with who saved each and when. **View** or **Download** an older one, or
**Restore** it, which adds its content as a new revision; nothing after it is lost.

![A Markdown doc's history with its last 10 revisions and Restore buttons](../../../assets/docs-history.png)

What's kept depends on the file and on where the server stores the Drive:

- Markdown and text files keep their last 10 revisions (the number is a server setting).
- PDFs and images keep older revisions only when the Drive is on object storage. Otherwise the history says there are
  no older revisions.

## Search

The search box in the Drive bar searches the whole Drive, whatever folder you're in: file names, and the text of PDFs,
Markdown and text files. It searches the [artifacts](/drive/agents/#artifacts) of the tasks you can read too, web pages by their
text (not their scripts or styles), and the pages of [outside sources](/drive/outside-sources/) linked to the repository. Put
words in double quotes, like `"stays red"`, to find them next to each other in that order.

![Search results with matching passages, PDF page numbers and a file found by its name](../../../assets/docs-search.png)

Results come best match first, twenty a page. Each file shows up to three passages with the words marked, in page
order; for a PDF, the page number opens the PDF at that page. A file that only matches by its name says **name
matches**. An artifact says **Artifact of #12** and its task's title, which opens the task's artifacts; the artifact's
name opens its page. Artifacts of tasks you can't read never show, and aren't counted either.

![Search results with two artifacts, each naming the task that published it](../../../assets/docs-search-artifacts.png)

Anorak reads each file's text once, in the background, a moment after it's uploaded or changed; until then, search
finds the file by its name only and the file's page says it's reading the text. Some files have no text search can use:

- **No text found**: a scanned PDF has pictures of pages, not text. Anorak doesn't read text from images (no OCR), so
  search finds the file by its name only. Images, Office files, audio, video and other files are found by their name
  too.
- **Text couldn't be read**: the PDF is password-protected or damaged, or reading it took too long or needed too much
  memory. The upload still worked; only search is affected. A password-protected PDF uploaded again without a
  password is read then.

Both show as a label in the list and a note on the file's page, and search lists Drive files like that under its
results so a miss is never silent. Search covers the first 8 MiB of a file's text; a file with more says so on its page. Only the latest
revision of a file is searched.

## Rename, move and delete

The **⋯** menu on a row or a file has **Rename or move**, which takes a new path (use `/` for folders), and
**Delete**, which moves the file with all its revisions to [Deleted files](#deleted-files). Links in other docs aren't
changed when a file moves.

## Deleted files

A deleted file or folder goes to **Deleted files**, the last view of the switch above the list, which shows how many
files it holds. Right after a delete, the list says where the file went, with **Undo** to put it straight back.

Deleted files stay there for 30 days (your administrator can change that), then they're deleted for good. Newest delete
first, each row shows the folder the file was in, who deleted it (a person, or an agent's task with the person
driving it), how long ago, and how many days it has left. A folder deleted at once is one group: **Restore folder**
puts all its files back, or restore them one by one.

- **Restore** puts a file back where it was, with its history. If a file has that path now, it asks for another name
  instead: nothing is replaced.
- **⋯ → Download** downloads it; **⋯ → Delete for good** deletes it with all its revisions.
- **Empty Deleted files** deletes everything in it for good, after you confirm.

Anyone who can read the code sees Deleted files and can download from it; restoring and deleting for good are for
people who can write the code. Deleted files still count toward the Drive's room until they go, and the line under
the list says how much of it they take. Search, the network drive, agents' Drive reading and pipelines started by
**Drive files changed** don't see them; restoring a file counts as uploading it for those pipelines. Artifacts don't go to Deleted
files: deleting one deletes it for good.

## On a phone

The Drive tab works in the [phone app](/phone-app/). Upload picks files from the phone, the list shows each
file's size and last change under its name, and the **⋯** menus open from the bottom of the screen. The search
box sits under the folder path. **Files** and **Artifacts** fill the top of the page, and an artifact's page puts
**Download** and **Copy** under its name.
