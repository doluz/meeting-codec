## 20 meetings (10 hours), 42 questions, seek budget 1500

Tokens are what the agent reads per question (estimated, see tokens/). Retrieved means that text holds the evidence for the right answer (for "not found" questions: claims no answer). It is an upper bound on accuracy, not accuracy.

| Way | Median tokens | p90 tokens | vs paste | Retrieved | Fits 200k context |
|---|---:|---:|---:|---:|---:|
| paste | 193,200 | 193,200 | 1× | 100% | 100% |
| grep | 23,567 | 55,123 | 1/8 | 100% | 100% |
| seek | 1,489 | 1,498 | 1/130 | 100% | 100% |
| codec | 1,905 | 3,401 | 1/101 | 100% | 100% |

Retrieved, by question kind:

| Kind | n | paste | grep | seek | codec |
|---|---:|---:|---:|---:|---:|
| current decision | 15 | 100% | 100% | 100% | 100% |
| exact quote | 4 | 100% | 100% | 100% | 100% |
| not found | 6 | 100% | 100% | 100% | 100% |
| when decided | 14 | 100% | 100% | 100% | 100% |
| who owns | 3 | 100% | 100% | 100% | 100% |

Keyframe: 1,905 tokens; 23 of 42 questions answered from it with no seek. Seek p99 8.6 ms (warm, in process). Writing digests costs about 8,511 tokens per meeting, once (the agent reads transcript.md and writes the digest). Folder: 165 KiB per hour of meetings.

