## 500 meetings (251 hours), 176 questions, seek budget 1500

Tokens are what the agent reads per question (estimated, see tokens/). Retrieved means that text holds the evidence for the right answer (for "not found" questions: claims no answer). It is an upper bound on accuracy, not accuracy.

| Way | Median tokens | p90 tokens | vs paste | Retrieved | 95% CI | Fits 200k context |
|---|---:|---:|---:|---:|---:|---:|
| paste | 4,810,954 | 4,810,954 | 1× | 100% | 98–100% | 0% |
| grep | 1,000,096 | 1,524,848 | 1/5 | 100% | 98–100% | 3% |
| seek | 1,485 | 1,499 | 1/3240 | 97% | 93–98% | 100% |
| codec | 3,380 | 3,397 | 1/1423 | 97% | 94–99% | 100% |
| codec-no-oracle | 3,385 | 3,397 | 1/1421 | 97% | 94–99% | 100% |
| codec-per-session | 1,864 | 1,878 | 1/2581 | 97% | 94–99% | 100% |
| codec-all-in | 6,127 | 6,141 | 1/785 | 97% | 94–99% | 100% |

Retrieved, by question kind:

| Kind | n | paste | grep | seek | codec | codec-no-oracle | codec-per-session | codec-all-in |
|---|---:|---:|---:|---:|---:|---:|---:|---:|
| current decision | 15 | 100% | 100% | 93% | 100% | 100% | 100% | 100% |
| exact quote | 87 | 100% | 100% | 94% | 94% | 94% | 94% | 94% |
| not found | 6 | 100% | 100% | 100% | 100% | 100% | 100% | 100% |
| when decided | 60 | 100% | 100% | 100% | 100% | 100% | 100% | 100% |
| who owns | 8 | 100% | 100% | 100% | 100% | 100% | 100% | 100% |

Keyframe: 1,899 tokens; 38 of 176 questions answered from it with no seek. Seek p99 38.7 ms (warm, in process). Writing digests costs about 8,526 tokens per meeting, once (the agent reads transcript.md and writes the digest). Folder: 315 KiB per hour of meetings.

Rows: codec = keyframe, plus seek only when the keyframe lacks the evidence (an oracle routing an agent cannot do; an upper bound). codec-no-oracle = keyframe + seek for every question. codec-per-session = seek + the keyframe spread over 5 questions per session. codec-all-in = codec-per-session + the digest cost spread over 2 questions per meeting. Retries and agent reasoning tokens are not counted.

