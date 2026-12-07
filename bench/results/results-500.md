## 500 meetings (251 hours), 176 questions, seek budget 1500

Tokens are what the agent reads per question (estimated, see tokens/). Retrieved means that text holds the evidence for the right answer (for "not found" questions: claims no answer). It is an upper bound on accuracy, not accuracy.

| Way | Median tokens | p90 tokens | vs paste | Retrieved | Fits 200k context |
|---|---:|---:|---:|---:|---:|
| paste | 4,810,954 | 4,810,954 | 1× | 100% | 0% |
| grep | 1,000,096 | 1,524,848 | 1/5 | 100% | 3% |
| seek | 1,486 | 1,498 | 1/3238 | 97% | 100% |
| codec | 3,369 | 3,387 | 1/1428 | 97% | 100% |

Retrieved, by question kind:

| Kind | n | paste | grep | seek | codec |
|---|---:|---:|---:|---:|---:|
| current decision | 15 | 100% | 100% | 93% | 100% |
| exact quote | 87 | 100% | 100% | 94% | 94% |
| not found | 6 | 100% | 100% | 100% | 100% |
| when decided | 60 | 100% | 100% | 100% | 100% |
| who owns | 8 | 100% | 100% | 100% | 100% |

Keyframe: 1,890 tokens; 39 of 176 questions answered from it with no seek. Seek p99 17.4 ms (warm, in process). Writing digests costs about 8,526 tokens per meeting, once (the agent reads transcript.md and writes the digest). Folder: 315 KiB per hour of meetings.

