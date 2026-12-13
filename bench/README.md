# Benchmark

This harness measures how many tokens an agent reads to answer one question about meetings.
It compares four ways to get the text for the answer.

| Way | What the agent reads |
|---|---|
| `paste` | All the transcripts, in full |
| `grep` | Each transcript line that contains a word of the question |
| `seek` | The output of `mcodec seek` with a budget of 1500 tokens |
| `codec` | The keyframe. If the keyframe does not hold the evidence, also the output of `seek`. The harness uses the known answer to decide this, which an agent cannot do, so this row is an upper bound. |
| `codec-no-oracle` | The keyframe and the output of `seek`, for every question |
| `codec-per-session` | The output of `seek`, plus the keyframe divided by the questions per session (`-session`, default 5) |
| `codec-all-in` | `codec-per-session`, plus the digest cost of a meeting divided by the questions asked per meeting (`-questions-per-meeting`, default 2) |

With `-no-digest` the harness applies no digests, so `seek` reads only transcripts and outlines. This is the baseline for the question "do the digests and the keyframe add anything over seek alone?". Its results are in `results/no-digest/`.

Each row has a 95% confidence interval (Wilson) for the share retrieved.

## What the harness does

1. It makes synthetic meetings with the package `internal/synth`.
   The meetings have 12 persons and 15 topics. Decisions change, actions close, and persons give opinions.
2. It encodes the meetings and applies a digest for each meeting.
   The digest is the digest that an agent writes. The harness makes it from the known facts of each meeting.
3. It makes questions of five kinds from the known facts:
   - `current decision`: "What is the current annual discount?"
   - `who owns`: "Who has to update the pricing page for the annual discount, and by when?"
   - `when decided`: "When did we last decide that the annual discount is 15 percent?"
   - `exact quote`: "What exactly did Chloe say about the hiring plan recruiter numbers on 2026-01-09?"
   - `not found`: "What did we decide about the office move?" The memory has no answer.
4. For each question and each way, it counts the tokens and examines the text.

A question of the kind `exact quote` has one correct answer only: the speaker said one line only about that topic and word in that meeting.
A question of the kind `when decided` asks for the last date. The same decision can occur in more than one meeting.

## Results

`bench/results/` contains the results for 1, 5, 20, 40 and 500 meetings.
Each run writes `results-<N>.md` and `results-<N>.json`. The JSON file also contains the questions and the evidence.

## Limits of the results

- The column "Retrieved" tells if the text holds the evidence for the correct answer.
  It is the maximum accuracy that an agent can get. It is not the accuracy of an agent.
- The harness does not measure an agent. The accuracy of an agent with a correct citation is not measured.
- The token counts come from the estimator in `tokens/`. The estimator does not count fewer tokens than tiktoken `cl100k_base` or `o200k_base` on the calibration samples. We did not measure the tokenizer of Claude.
- The meetings are synthetic. Real meetings have more words that are not important, and more variation.
- The cost to write the digests (about 8,500 tokens for each meeting, one time) is only in the row `codec-all-in`.
- The digests come from the known facts of each meeting. Digests that an agent writes can miss items.

## Run the benchmark

1. Run the benchmark for 20 meetings:

   ```bash
   go run ./bench -meetings 20 -questions 50
   ```

2. To write the results to files, add `-out`:

   ```bash
   go run ./bench -meetings 500 -questions 200 -out bench/results
   ```

   The run for 500 meetings takes approximately 5 minutes.
3. To see the seek output for one kind of question, add `-show`:

   ```bash
   go run ./bench -meetings 20 -show "exact quote"
   ```

4. To keep the memory folder for an examination, add `-keep <folder>`.

## Run the benchmark with an agent

The harness does not start an agent. To measure the accuracy of an agent, do these steps:

1. Run the benchmark with `-out` and `-keep <folder>`.
2. Set `MEETING_CODEC_HOME` to `<folder>/mem`.
3. Install the skill in the agent: `mcodec setup --agent <name> --no-encode`.
4. Give each question from `results-<N>.json` to a new session of the agent.
5. For each answer, record these items:
   - Is the answer correct, compared with the evidence?
   - Does the answer give a span, and does `mcodec show <span> --verify <hash>` give exit code 0?
   - How many tokens did the agent use? Get the number from the agent.
6. Do each question two times or more, and compare the results.
