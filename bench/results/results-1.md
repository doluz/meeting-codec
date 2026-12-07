## 1 meeting (0.5 hours), 9 questions, seek budget 1500

Tokens are what the agent reads per question (estimated, see tokens/). Retrieved means that text holds the evidence for the right answer (for "not found" questions: claims no answer). It is an upper bound on accuracy, not accuracy.

| Way | Median tokens | p90 tokens | vs paste | Retrieved | Fits 200k context |
|---|---:|---:|---:|---:|---:|
| paste | 9,386 | 9,386 | 1× | 100% | 100% |
| grep | 0 | 6,070 | - | 100% | 100% |
| seek | 84 | 1,500 | 1/112 | 100% | 100% |
| codec | 301 | 1,597 | 1/31 | 100% | 100% |

Retrieved, by question kind:

| Kind | n | paste | grep | seek | codec |
|---|---:|---:|---:|---:|---:|
| current decision | 2 | 100% | 100% | 100% | 100% |
| not found | 6 | 100% | 100% | 100% | 100% |
| when decided | 1 | 100% | 100% | 100% | 100% |

Keyframe: 218 tokens; 3 of 9 questions answered from it with no seek. Seek p99 8.8 ms (warm, in process). Writing digests costs about 7,891 tokens per meeting, once (the agent reads transcript.md and writes the digest). Folder: 150 KiB per hour of meetings.

