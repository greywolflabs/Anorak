---
title: Voice typing
head:
  - tag: title
    content: "Talk instead of typing: Voice typing | Anorak"
description: Click the mic in Home's prompt box or a task's reply box and talk instead of typing, after an admin points Anorak at a speech server you run, such as a Whisper server.
---

**Voice typing** lets people talk instead of typing in a prompt box. Anorak doesn't turn speech into text itself: a site
administrator points it at a speech server once, and Anorak's server passes the sound there and the words back.

## Talk instead of typing

Home's prompt box, also on a repository's or project's AI page, has a mic just left of **Start task** once an
administrator has [set voice typing up](#set-it-up), and so has a task's reply box, just left of send (see
[In a task's reply box](#in-a-tasks-reply-box)).

![Home's prompt box while it listens: the words said so far in the box, the last few still grey, a red stop button with a level meter and a timer where Work and Plan were, and the line under the box saying the voice goes to this Anorak's speech server and nothing is kept](../../../assets/voice-typing-listening.png)

1. Click the mic, or press `Ctrl+Shift+Space` (`⌘⇧Space` on a Mac) with the cursor in the box. The first time, the
   browser asks whether Anorak may use the microphone.
2. Talk. The words show up where the cursor was, replacing any text you had picked. Grey words may still change as
   more sound arrives; the others are settled. The mic turns into a red stop button with a level meter and a timer.
3. Stop with the red button, `Esc`, `Enter` or `Ctrl+Shift+Space` again. `Enter` only stops listening: it never sends
   half a sentence. A small spinner shows while the last words come back.

Then the box is ordinary text again: fix a word, type more or talk again, and send as usual. Nothing is sent by
itself. The box doesn't take typing while it listens, so the words can't land in the wrong place.

When it can't work, a line under the box says why and what to do, and every word already in the box stays:

- **The browser blocked the microphone**: allow it for this site in the browser's address bar, then click the mic
  again.
- **No microphone was found**: plug one in, or pick one in your system's sound settings.
- **The speech server isn't answering**: keep talking, your words are written out when it answers; or it stopped
  answering, so the last words weren't written out. Administrators get a **Check Voice typing** link to the setting.
- **The connection to Anorak dropped**, or a [limit](#while-someone-talks) stopped the recording: what was heard so far
  is kept.

![Home's prompt box with the mic back to grey and a red line under the box: the browser blocked the microphone, allow it for this site in the browser's address bar, then try again](../../../assets/voice-typing-blocked.png)

### In a task's reply box

The reply box under a task's chat has the same mic, just left of send (and of **Stop and send**), and it works the
same way. It also works while the agent works, so you can talk out your next message meanwhile.

![A task's reply box while it listens and the agent works: the words in the box, the last one grey, the level meter, timer and red stop button left of a dimmed send button, and the line under it saying the voice goes to this Anorak's speech server, nothing is kept, and Esc stops listening](../../../assets/voice-typing-reply.png)

- While it listens, the line under the box says where your voice goes and that `Esc` stops listening.
- Send waits for your words: while it listens, send, **Stop and send** and `Enter` only stop it and send nothing, and
  once you've stopped they work again when the last words are in. Then the message goes, or
  [waits for the agent](/ai-workspace/#send-a-message-while-it-works), as a typed one does.
- Something else that writes in the box meanwhile, such as a note on a changed line, goes in around your words; if it
  changes the words themselves, listening stops and the box keeps what's there.
- If you may only comment on the task, the mic is next to **Comment**.

The mic is hidden, not greyed out, while voice typing is off, and on a page the browser won't let use a microphone (see
below). If your system or another program already uses `Ctrl+Shift+Space`, such as an input method on Linux, click
the mic instead.

![Site Administration › Agents › Voice typing: the switch, the speech server's address, key, language, words it should know and model, the Test with my voice button, and a Test with a sample that heard the sample's words](../../../assets/voice-typing-admin.png)

## Where your voice goes

The browser sends the sound to Anorak's own address, and Anorak's server sends it only to the speech server address
the admin saved (or, for the admin's own tests on the Voice typing section, the address typed there). Nothing is kept:
no sound is written to disk or to a log, and no transcript is stored. The text exists only in the box, as typed text
does.

## Set it up

You need a speech server that Anorak's server can reach. Any of these works:

- **[whisper.cpp](https://github.com/ggml-org/whisper.cpp)'s server** (`whisper-server`), such as
  `whisper-server -m models/ggml-large-v3-turbo.bin --host 0.0.0.0 --port 8080`. Anorak sends it 16 kHz WAV, so it
  needs no `--convert`.
- **[Speaches](https://speaches.ai)** (faster-whisper) or another server with an OpenAI-style
  `/v1/audio/transcriptions` address.
- **OpenAI** itself, at `https://api.openai.com` with your API key, or another service with the same kind of address.

Then, as a site administrator, open **Site Administration → Agents → Voice typing**:

1. Tick **Show a mic in the prompt boxes**.
2. **Speech server address**: where the server answers, such as `http://whisper.example.lan:8080`. It must start
   with `http://` or `https://`; an address on your own network is fine. A full address such as
   `http://whisper.example.lan:8080/inference` works too.
3. **Key**: only if the server asks for one. It's stored encrypted, never shown again (only its last four characters),
   and sent only to this address. Saving a new address drops the saved key, so type it again with the new address.
4. **Language**: **Browser language** uses each person's browser language, and works it out from the sound when it's
   one Whisper doesn't know. **From the sound (slower)** always works it out from the sound, for people who speak
   another language than their browser's; a whisper.cpp server then takes about twice as long for every part. Or pick
   one language for everyone.
5. **Words it should know**: names it would otherwise misspell, comma separated, such as `Anorak, Proxmox, Kubernetes`.
   They're sent to the server as a hint.
6. **Model**: only for OpenAI-style servers, which need a model's name, such as `whisper-1` for OpenAI. Leave it empty
   and Anorak picks one the server lists.
7. **Test with my voice** records five seconds from your own microphone (the browser asks first) and sends them to the
   server as the form has it, saved or not. The words show while you talk, then what it heard, how long that took and
   which kind of server answered. It works before the switch is ticked, so you can try it before everyone gets the mic.
   **Test with a sample** does the same with an 11-second public-domain clip of John F. Kennedy's 1961 inaugural
   address, for when you have no microphone at hand. With **Browser language** it goes as English, which it is.
8. **Save**. Anorak asks the server once with a short silent clip to find which kind it is, and says whether it
   answered. A server that doesn't answer still lets the setting save.

When something's wrong, the test says what in plain words: the server didn't answer (check the address, and that
Anorak's server can reach it), the key is wrong, the address isn't a speech server, or the server's own error message.
Anorak never follows a redirect to another address.

Browsers let a page use the microphone only over `https://` or on `localhost`. When Anorak's address starts with
`http://`, the section says so, and the mic stays hidden until Anorak is served over `https://`.

## While someone talks

The browser turns the microphone's sound into 16 kHz mono and sends it to Anorak in small pieces. Anorak keeps the
part not yet written out in memory and:

- about every second and a half while you talk, writes out what's been said so far, shown grey while it may still
  change;
- at a short pause in talking (about 0.6 seconds), writes that part out once more and settles it: settled words don't
  change while you keep talking. Without a pause for 25 seconds, it cuts at the quietest moment of the last few
  seconds instead, which is almost always between two words;
- sends the last sentence or two it settled, with the words it should know, as a hint, so the next part follows on;
- when you stop, writes out a recording of 2 minutes or less that it settled in more than one part once more as a
  whole, which gets sentences and punctuation better, and uses that text if it worked and kept nearly all the words.

If the speech server stops answering, the words written so far stay, and the rest is tried again at the next pause or
when you stop.

So one person can't tie up the server, each recording has limits. When one is reached, the recording stops by itself,
keeps what was heard, and says why:

| Limit | What happens |
| --- | --- |
| One recording per person | starting another (in another tab, say) stops the first |
| 5 minutes per recording | it stops |
| A minute without talking | it stops |
| 10 seconds without any sound arriving from the microphone | it stops |
| 30 minutes of recording per person in an hour | it stops, and new ones are refused until the hour has room |
| `MAX_RECORDINGS` at once for the whole Anorak, 8 unless set | one more is told "Voice typing is busy, try again in a moment". A recording stopped by its person's next one still writes out its last words beside it |

Calls made while someone talks are dropped when the speech server is already busy (`MAX_SPEECH_CALLS`); the words then
come at the next pause. Settling calls and the last ones always wait their turn.

## Set it in app.ini

Each value can be set in the `[anorak.voice_typing]` section of `app.ini` instead. A value set there shows on the page
but can't be changed there or through the API, and the page says so.

| Key | What it sets |
| --- | --- |
| `ENABLED` | `true` or `false`: whether people get the mic |
| `ADDRESS` | the speech server's address |
| `KEY` | the key, when the server asks for one; needs `ADDRESS` beside it, as the key goes only to that address |
| `LANGUAGE` | a language code such as `en`, `auto` to work it out from the sound, or empty for each person's browser language |
| `WORDS` | words it should know, comma separated |
| `MODEL` | the model OpenAI-style servers are asked for |
| `MAX_SPEECH_CALLS` | how many calls go to the speech server at once, for the whole Anorak, `2` unless set (1 to 16) |
| `MAX_RECORDINGS` | how many people may record at once, for the whole Anorak, `8` unless set (1 to 1000) |

At most `MAX_SPEECH_CALLS` calls reach the speech server at once, tests included, so many people talking at once can't
overload it: the calls that settle words wait their turn, and the ones made while someone talks are dropped when it's
busy.

## From a script or an agent

A site administrator's token with the admin scope can do the same through the API:

- `GET /api/v1/admin/agents/voice-typing` reads the setting. The key is never part of it: `key_set` and
  `key_last_four` say whether one is saved.
- `PATCH /api/v1/admin/agents/voice-typing` changes the fields given, such as
  `{"enabled": true, "address": "http://whisper.example.lan:8080"}`, and answers what the server said to the silent
  clip. `"key": ""` removes the key.
- `POST /api/v1/admin/agents/voice-typing/test` sends the sample to the saved server, or your own clip as a multipart
  field named `file`: a WAV of 16 kHz mono 16-bit sound, at most 2 MiB.

The full details are in the API's Swagger page, under **admin**.
