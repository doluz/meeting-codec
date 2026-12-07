## 5 meetings (2.5 hours), 23 questions, seek budget 1500

Tokens are what the agent reads per question (estimated, see tokens/). Retrieved means that text holds the evidence for the right answer (for "not found" questions: claims no answer). It is an upper bound on accuracy, not accuracy.

| Way | Median tokens | p90 tokens | vs paste | Retrieved | Fits 200k context |
|---|---:|---:|---:|---:|---:|
| paste | 47,966 | 47,966 | 1× | 100% | 100% |
| grep | 11,903 | 18,134 | 1/4 | 100% | 100% |
| seek | 1,482 | 1,499 | 1/32 | 100% | 100% |
| codec | 1,500 | 1,584 | 1/32 | 100% | 100% |

Retrieved, by question kind:

| Kind | n | paste | grep | seek | codec |
|---|---:|---:|---:|---:|---:|
| current decision | 7 | 100% | 100% | 100% | 100% |
| exact quote | 1 | 100% | 100% | 100% | 100% |
| not found | 6 | 100% | 100% | 100% | 100% |
| when decided | 4 | 100% | 100% | 100% | 100% |
| who owns | 5 | 100% | 100% | 100% | 100% |

Keyframe: 1,500 tokens; 16 of 23 questions answered from it with no seek. Seek p99 7.3 ms (warm, in process). Writing digests costs about 8,335 tokens per meeting, once (the agent reads transcript.md and writes the digest). Folder: 159 KiB per hour of meetings.

