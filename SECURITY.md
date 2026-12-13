# Security

Meeting Codec keeps a copy of your meetings on your machine. We treat bugs that could expose that copy, or let meeting text steer an agent, as security bugs.

## Report a vulnerability

Use **Report a vulnerability** on the repository's Security tab (GitHub private vulnerability reporting). Please do not open a public issue. Include the version (`mcodec --version`), the command you ran and what you saw. Do not attach real meeting content; a synthetic transcript that shows the problem is enough.

We aim to reply within three working days and to ship a fix or a mitigation within 30 days.

## What is in scope

- Reading or writing outside the memory folder, or file modes wider than 0700/0600.
- Secrets said in a meeting reaching disk unredacted.
- Meeting text that reaches an agent outside the `│` data fence.
- Connector credentials sent anywhere but the source's own host.
- `purge` deleting anything that is not a Meeting Codec folder.

## What the codec does not do

It sends no telemetry. It makes network requests only to the sources and export targets you configure, and the optional local webhook for `stream` listens on 127.0.0.1 only.
