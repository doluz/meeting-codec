## 5 meetings (2.5 hours), 23 questions, seek budget 1500, no digests (seek reads transcripts and outlines only)

Tokens are what the agent reads per question (estimated, see tokens/). Retrieved means that text holds the evidence for the right answer (for "not found" questions: claims no answer). It is an upper bound on accuracy, not accuracy.

| Way | Median tokens | p90 tokens | vs paste | Retrieved | 95% CI | Fits 200k context |
|---|---:|---:|---:|---:|---:|---:|
| paste | 47,966 | 47,966 | 1× | 100% | 86–100% | 100% |
| grep | 11,903 | 18,134 | 1/4 | 100% | 86–100% | 100% |
| seek | 1,483 | 1,500 | 1/32 | 61% | 41–78% | 100% |
| codec | 1,744 | 1,761 | 1/28 | 61% | 41–78% | 100% |
| codec-no-oracle | 1,744 | 1,761 | 1/28 | 61% | 41–78% | 100% |
| codec-per-session | 1,535 | 1,552 | 1/31 | 61% | 41–78% | 100% |
| codec-all-in | 1,535 | 1,552 | 1/31 | 61% | 41–78% | 100% |

Retrieved, by question kind:

| Kind | n | paste | grep | seek | codec | codec-no-oracle | codec-per-session | codec-all-in |
|---|---:|---:|---:|---:|---:|---:|---:|---:|
| current decision | 7 | 100% | 100% | 0% | 0% | 0% | 0% | 0% |
| exact quote | 1 | 100% | 100% | 100% | 100% | 100% | 100% | 100% |
| not found | 6 | 100% | 100% | 100% | 100% | 100% | 100% | 100% |
| when decided | 4 | 100% | 100% | 50% | 50% | 50% | 50% | 50% |
| who owns | 5 | 100% | 100% | 100% | 100% | 100% | 100% | 100% |

Keyframe: 261 tokens; 0 of 23 questions answered from it with no seek. Seek p99 6.9 ms (warm, in process). Writing digests costs about 0 tokens per meeting, once (the agent reads transcript.md and writes the digest). Folder: 147 KiB per hour of meetings.

Rows: codec = keyframe, plus seek only when the keyframe lacks the evidence (an oracle routing an agent cannot do; an upper bound). codec-no-oracle = keyframe + seek for every question. codec-per-session = seek + the keyframe spread over 5 questions per session. codec-all-in = codec-per-session + the digest cost spread over 2 questions per meeting. Retries and agent reasoning tokens are not counted.

