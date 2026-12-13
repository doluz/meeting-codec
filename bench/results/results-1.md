## 1 meeting (0.5 hours), 9 questions, seek budget 1500

Tokens are what the agent reads per question (estimated, see tokens/). Retrieved means that text holds the evidence for the right answer (for "not found" questions: claims no answer). It is an upper bound on accuracy, not accuracy.

| Way | Median tokens | p90 tokens | vs paste | Retrieved | 95% CI | Fits 200k context |
|---|---:|---:|---:|---:|---:|---:|
| paste | 9,386 | 9,386 | 1× | 100% | 70–100% | 100% |
| grep | 0 | 6,070 | - | 100% | 70–100% | 100% |
| seek | 84 | 1,482 | 1/112 | 100% | 70–100% | 100% |
| codec | 321 | 1,618 | 1/29 | 100% | 70–100% | 100% |
| codec-no-oracle | 324 | 1,721 | 1/29 | 100% | 70–100% | 100% |
| codec-per-session | 131 | 1,529 | 1/72 | 100% | 70–100% | 100% |
| codec-all-in | 4,076 | 5,474 | 1/2 | 100% | 70–100% | 100% |

Retrieved, by question kind:

| Kind | n | paste | grep | seek | codec | codec-no-oracle | codec-per-session | codec-all-in |
|---|---:|---:|---:|---:|---:|---:|---:|---:|
| current decision | 2 | 100% | 100% | 100% | 100% | 100% | 100% | 100% |
| not found | 6 | 100% | 100% | 100% | 100% | 100% | 100% | 100% |
| when decided | 1 | 100% | 100% | 100% | 100% | 100% | 100% | 100% |

Keyframe: 239 tokens; 3 of 9 questions answered from it with no seek. Seek p99 5.6 ms (warm, in process). Writing digests costs about 7,891 tokens per meeting, once (the agent reads transcript.md and writes the digest). Folder: 150 KiB per hour of meetings.

Rows: codec = keyframe, plus seek only when the keyframe lacks the evidence (an oracle routing an agent cannot do; an upper bound). codec-no-oracle = keyframe + seek for every question. codec-per-session = seek + the keyframe spread over 5 questions per session. codec-all-in = codec-per-session + the digest cost spread over 2 questions per meeting. Retries and agent reasoning tokens are not counted.

