## 40 meetings (20 hours), 50 questions, seek budget 1500

Tokens are what the agent reads per question (estimated, see tokens/). Retrieved means that text holds the evidence for the right answer (for "not found" questions: claims no answer). It is an upper bound on accuracy, not accuracy.

| Way | Median tokens | p90 tokens | vs paste | Retrieved | Fits 200k context |
|---|---:|---:|---:|---:|---:|
| paste | 382,422 | 382,422 | 1× | 100% | 0% |
| grep | 53,860 | 108,282 | 1/7 | 100% | 100% |
| seek | 1,490 | 1,499 | 1/257 | 100% | 100% |
| codec | 1,990 | 3,405 | 1/192 | 100% | 100% |

Retrieved, by question kind:

| Kind | n | paste | grep | seek | codec |
|---|---:|---:|---:|---:|---:|
| current decision | 15 | 100% | 100% | 100% | 100% |
| exact quote | 9 | 100% | 100% | 100% | 100% |
| not found | 6 | 100% | 100% | 100% | 100% |
| when decided | 16 | 100% | 100% | 100% | 100% |
| who owns | 4 | 100% | 100% | 100% | 100% |

Keyframe: 1,907 tokens; 24 of 50 questions answered from it with no seek. Seek p99 8.4 ms (warm, in process). Writing digests costs about 8,454 tokens per meeting, once (the agent reads transcript.md and writes the digest). Folder: 167 KiB per hour of meetings.

