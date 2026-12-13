## 500 meetings (251 hours), 176 questions, seek budget 1500, no digests (seek reads transcripts and outlines only)

Tokens are what the agent reads per question (estimated, see tokens/). Retrieved means that text holds the evidence for the right answer (for "not found" questions: claims no answer). It is an upper bound on accuracy, not accuracy.

| Way | Median tokens | p90 tokens | vs paste | Retrieved | 95% CI | Fits 200k context |
|---|---:|---:|---:|---:|---:|---:|
| paste | 4,810,954 | 4,810,954 | 1× | 100% | 98–100% | 0% |
| grep | 1,000,096 | 1,524,848 | 1/5 | 100% | 98–100% | 3% |
| seek | 1,490 | 1,499 | 1/3229 | 61% | 54–68% | 100% |
| codec | 1,788 | 1,796 | 1/2691 | 64% | 57–71% | 100% |
| codec-no-oracle | 1,788 | 1,796 | 1/2691 | 64% | 57–71% | 100% |
| codec-per-session | 1,549 | 1,558 | 1/3106 | 64% | 57–71% | 100% |
| codec-all-in | 1,549 | 1,558 | 1/3106 | 64% | 57–71% | 100% |

Retrieved, by question kind:

| Kind | n | paste | grep | seek | codec | codec-no-oracle | codec-per-session | codec-all-in |
|---|---:|---:|---:|---:|---:|---:|---:|---:|
| current decision | 15 | 100% | 100% | 0% | 0% | 0% | 0% | 0% |
| exact quote | 87 | 100% | 100% | 98% | 98% | 98% | 98% | 98% |
| not found | 6 | 100% | 100% | 100% | 100% | 100% | 100% | 100% |
| when decided | 60 | 100% | 100% | 18% | 25% | 25% | 25% | 25% |
| who owns | 8 | 100% | 100% | 75% | 88% | 88% | 88% | 88% |

Keyframe: 298 tokens; 0 of 176 questions answered from it with no seek. Seek p99 49.4 ms (warm, in process). Writing digests costs about 0 tokens per meeting, once (the agent reads transcript.md and writes the digest). Folder: 145 KiB per hour of meetings.

Rows: codec = keyframe, plus seek only when the keyframe lacks the evidence (an oracle routing an agent cannot do; an upper bound). codec-no-oracle = keyframe + seek for every question. codec-per-session = seek + the keyframe spread over 5 questions per session. codec-all-in = codec-per-session + the digest cost spread over 2 questions per meeting. Retries and agent reasoning tokens are not counted.

