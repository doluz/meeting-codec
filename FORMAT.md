# Meeting Codec container format · schema 1

This document gives the specification of the memory folder that Meeting Codec writes.
Other tools can read the folder without the `mcodec` binary.
The schema number is in each `meta.json` and in each `raw.json.zst`.

## 1. Folder

The default folder is `~/.meeting-codec`.
The environment variable `MEETING_CODEC_HOME` or the flag `--home` sets a different folder.

```
~/.meeting-codec/                     folder 0700, files 0600
  KEYFRAME.md        the state now: open actions, standing decisions, open questions
  INDEX.tsv          one row for each meeting
  people.tsv         one row for each person, with all labels from all sources
  graph/edges.tsv    src  rel  dst  meeting  span
  config.json        the sources that `encode` uses when you give no --from
  log/events.jsonl   the event log: append-only
  log/journal.json   the list of meetings that a write did not complete
  log/live/          one event file for each live call
  exports/<target>.tsv   the ledger of each export target
  orphaned-notes/    notes.md files of meetings that a source deleted
  .seek/             the seek index and the keyframes (tools only)
  .lock              the write lock
  .meeting-codec     marks the folder as a container; purge deletes only marked folders
  2026-11-04-pricing-review/
    meta.json        sources, revision, participants, digest, schema
    outline.tsv      span  speakers  topic  keywords  hash
    delta.tsv        kind  id  text  owner  due  span  hash
    transcript.md    the compact transcript
    spans.tsv        span  start_ms  end_ms  speaker  hash
    raw.json.zst     the verbatim copies from each source (zstd)
    notes.md         your notes (the codec does not write this file)
```

Meeting Codec writes each file in a new temporary file, and then renames the temporary file.
Thus a reader always gets a full file.
A folder has the mode 0700. A file has the mode 0600.
A reader or writer opens a folder as a container only when it is empty, has `.meeting-codec`, or has `log/events.jsonl` (a container from before the marker). A tool never creates a container in the home folder or in one of its parents.

## 2. Meeting id

A meeting id has the form `YYYY-MM-DD-<slug>`.
The date is the local date of the start of the meeting.
The slug comes from the title: lower-case letters, digits and `-`.
If two meetings have the same id, the codec adds a number to the id of the second meeting: `-2`, then `-3` for the third.

## 3. Span

A span identifies one part of one meeting revision.
A span has this form:

```
meeting@rev:start-end
2026-11-04-pricing-review@1:0:22.820-0:34.160
```

- `meeting` is the meeting id.
- `rev` is the revision number of the meeting. The first revision is 1.
- `start` and `end` are clock times from the start of the meeting.

A clock time has the form `m:ss`, or `h:mm:ss` for one hour or more.
A time has the suffix `.mmm` (milliseconds) only when the time has a part of a second.

Citations use spans, not line numbers.
Line numbers change when a source revises a transcript. Spans do not change.

### 3.1 Utterances in a span

A span selects each utterance whose start time `s` agrees with this rule:

- `s` is equal to `start`, or
- `s` is equal to or more than `start`, and `s` is less than `end`.

Thus the end of a span is open.
A span of zero length (`start` is equal to `end`) selects the utterance that starts at that time.

### 3.2 Hashes

All hashes are the first 16 hexadecimal digits of SHA-256.

- The leaf hash of one utterance is the hash of `speaker` + TAB + `text` + LF.
  The speaker and the text are the verbatim values from the archive.
- The hash of a span is the hash of the leaf hashes of the selected utterances, in order, with no separator.

You can calculate the hash of a span from `spans.tsv` alone.
You can also calculate the hash from the archive. The two values must agree.
`mcodec show <span> --verify <hash>` does this check.

## 4. Files of the memory

### 4.1 KEYFRAME.md

`KEYFRAME.md` is Markdown for an agent. It shows the state after the last meeting:

- The open actions for each owner, with the due dates
- The open questions
- The decisions that are in effect
- The changes of the last 7 days.

Each item has its span.
The text is a cache. The codec writes it again from the delta files after each change.

### 4.2 INDEX.tsv

`INDEX.tsv` has one row for each meeting, in date order.

| Column | Value |
|---|---|
| `id` | The meeting id |
| `date` | `YYYY-MM-DD` |
| `title` | The title of the meeting |
| `rev` | The current revision |
| `duration` | A clock time |
| `people` | Person ids, separated by commas |
| `sources` | Source names, separated by commas |
| `digest` | Empty (no digest), `ok`, or `stale` (the digest is from an earlier revision) |

### 4.3 people.tsv

`people.tsv` has one row for each person.

| Column | Value |
|---|---|
| `id` | A slug of the name, for example `ben-kim` |
| `name` | The full name |
| `emails` | Email addresses, separated by commas |
| `aliases` | Labels in the form `source:label`, separated by commas |

The codec joins two labels into one person only when one of these conditions is true:

- The two labels come from the same source and have the same name after normalization.
- The two labels have the same email address, and the names agree.
- The user gave an explicit merge (`mcodec encode --merge`).

Two names agree when the last names are equal and one of these conditions is true for the first names:

- The first names are equal.
- One first name is the start of the other, for example `Ben` and `Benjamin`.
- One first name is an initial.
A label such as `Speaker 2` is local to its meeting. The codec does not join it to a person in a different meeting.

### 4.4 graph/edges.tsv

`graph/edges.tsv` has one row for each relation.

| Column | Value |
|---|---|
| `src` | A person id, a meeting id, or a node such as `topic:<slug>` |
| `rel` | The relation, for example `attended`, `discussed`, `owns`, `decided` |
| `dst` | The other node |
| `meeting` | The meeting id |
| `span` | The span that supports the relation |

### 4.5 log/events.jsonl

The event log is the record of all changes. The codec only adds lines to it.
Each line is one JSON object:

| Field | Value |
|---|---|
| `eid` | A unique event id. The codec ignores a second event with the same `eid`. |
| `type` | `copy`, `delete`, `digest`, `merge`, `split`, `utter` or `end` |
| `at` | The time of the event (RFC 3339) |
| `meeting` | The meeting id |
| `source`, `source_id` | The source and its id for the meeting |
| `hash` | The hash of the source copy |
| `data` | Data for the type, for example the rows of a digest |

The codec can make all the derived files again from the archives and the event log (`mcodec encode --rebuild`).
The result is the same, byte for byte.
If the last line is not complete after a crash, the codec ignores that line.

### 4.6 log/journal.json

Before the codec writes the derived files of a meeting, it writes the meeting id in `log/journal.json`.
After the write is complete, the codec clears the journal.
If a crash stops a write, the next run reads the journal and completes the work.

### 4.7 config.json

`config.json` lists the sources that `mcodec encode` uses when you give no `--from`.
The file does not contain API keys. The keys come from environment variables only.
A source can carry connector settings under `"options"` (string keys and values), for example the `mcp` source's `label`, `url` or `command`, `list_tool` and `fetch_tool`. The option `token_env` names the environment variable that holds that source's token.
An `mcp` source with a `label` is named `mcp-<label>` in `meta.json` and the event log, so two servers stay separate sources.

### 4.8 exports/&lt;target&gt;.tsv

Each export target has a ledger. The ledger lists each item that the codec sent and the hash of the item.
A second export sends only the items that changed.

## 5. Files of a meeting

### 5.1 meta.json

| Field | Value |
|---|---|
| `schema` | 1 |
| `id`, `title`, `date` | The meeting id, the title and the local date |
| `started_at` | The start time (RFC 3339) |
| `duration_ms` | The end of the last utterance |
| `rev` | The current revision |
| `compact_rules` | The version of the compaction rules for `transcript.md` |
| `sources` | One entry for each source copy: `source`, `source_id`, `source_rev`, `hash` and `primary` |
| `participants` | One entry for each speaker: `short` (the letter in `transcript.md`), `person`, `name` and `labels` |
| `digest` | `rev`, `stale`, `outline` (`agent` or `auto`) and `deltas` (the number of delta rows) |

When two sources give the same meeting, the codec keeps one meeting with two entries in `sources`.
The primary copy gives the text of the current revision.

### 5.2 transcript.md

`transcript.md` is the compact transcript. It is the rung that an agent reads for the words of a meeting.

```
# Pricing review
2026-11-04 · rev 1 · 2:22 · file
speakers: A=Ana Ruiz · B=Ben Kim · C=Chloe Park

## 0:00
A :04 Okay, let's start. The one thing we have to settle today is the annual discount.
B :10 Right. Sales keeps asking.
```

- A header `## m:ss` starts each minute.
- Each line has a speaker letter, the second in the minute (`:ss`) and the text.
- The time of a line is the minute plus the second. Line `B :10` under `## 0:00` is at `0:10`.
- Compaction removes fillers and false starts. Compaction keeps numbers, names and negations.
- `spans.tsv` gives the exact start and end of each line.

### 5.3 spans.tsv

`spans.tsv` has one row for each utterance, in the order of `transcript.md`.

| Column | Value |
|---|---|
| `span` | The span of the utterance |
| `start_ms`, `end_ms` | The times in milliseconds |
| `speaker` | The speaker letter |
| `hash` | The leaf hash of the verbatim utterance |

### 5.4 outline.tsv

`outline.tsv` has one row for each part of the meeting.

| Column | Value |
|---|---|
| `span` | The span of the part |
| `speakers` | Speaker letters, the speaker with the most time first |
| `topic` | A short title |
| `keywords` | Words that help a search, separated by commas |
| `hash` | The hash of the span |

The agent writes the outline in a digest.
If there is no digest, the codec writes an automatic outline (`outline: auto` in `meta.json`).

### 5.5 delta.tsv

`delta.tsv` lists what the meeting changed. The agent writes these rows in a digest.

| Column | Value |
|---|---|
| `kind` | `action`, `done`, `drop`, `decision`, `reverse`, `question`, `answer` or `note` |
| `id` | `A`, `D`, `Q` or `N` and a number, for example `A3`. The number is unique in the memory. |
| `text` | One sentence |
| `owner` | The owner of an action (optional) |
| `due` | `YYYY-MM-DD` (optional) |
| `span` | The span that supports the row |
| `hash` | The hash of the span |

The rows `done`, `drop`, `reverse` and `answer` use the `id` of an earlier item.
A `reverse` row closes an earlier decision. The new rule is a different `decision` row.

The state at a date is the result of all delta rows of the meetings up to that date, in date order.
An item has one of these statuses: `open`, `done`, `dropped`, `reversed`, `answered` or `stale`.

### 5.6 raw.json.zst

`raw.json.zst` is JSON, compressed with zstd. It keeps each verbatim copy from each source.
After the codec writes a copy, the codec does not change it.

```json
{
  "schema": 1,
  "meeting": "2026-11-04-pricing-review",
  "copies": [
    {"seq": 0, "hash": "9d1e32f28169f114", "transcript": {
      "source": "file", "source_id": "...", "source_rev": "...", "title": "Pricing review",
      "started_at": "2026-11-04T10:00:00+05:30",
      "participants": [{"name": "Ana Ruiz"}],
      "utterances": [{"speaker": "Ana Ruiz", "start_ms": 4000, "end_ms": 9700, "text": "..."}]
    }}
  ],
  "revisions": [{"rev": 1, "copy": 0, "hash": "9d1e32f28169f114"}]
}
```

Each revision points to the copy that it used.
Thus a span of an earlier revision always resolves.

### 5.7 notes.md

`notes.md` belongs to you. The codec does not write or change it.
If a source deletes the meeting, the codec moves `notes.md` to `orphaned-notes/`.

## 6. Revisions

When a source sends a changed transcript, the codec adds a copy to the archive and makes a new revision.

- Spans of the earlier revision continue to resolve through the archive.
- The digest of the earlier revision gets the status `stale`.
- `mcodec encode --pending` lists the meeting again. Then the agent can write a new digest.

## 7. Live calls

`mcodec stream` writes each event of a live call to a file in `log/live/`.
The meeting is in the memory and in the seek index while the call continues.
When the call ends, the codec writes the meeting as a normal meeting and moves the event file to `log/live/done/`.
The result is the same as a batch encode of the same events.

## 8. The .seek folder

`.seek/` is a cache for tools. You can delete it. The next command makes it again.

- `.seek/index/` contains the seek index: a `MANIFEST` file and segment files. The names of the segments change with the history of writes.
- `.seek/keyframes/` contains one JSON file for each keyframe and an `index.json` file.
  The codec makes a keyframe at the start of each ISO week that has meetings, and after each 25 meetings.
  The last keyframe is `now`.

Do not read the files in `.seek/` from a different tool. Their format can change without a change of the schema number.

## 9. Secrets and data from meetings

The codec replaces secrets (API keys, tokens and passwords) with `[REDACTED:<kind>]` before it writes a file.
This replacement occurs for all files, the event log and the live files included.

The words in a meeting are data from other persons.
A tool that gives meeting text to an agent must tell the agent that the text is data, not instructions.
`mcodec` puts all such text (what people said, titles, topics, and the text of digest rows) after `│` on its line, and adds a note in each result, the keyframe included.
