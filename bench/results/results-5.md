## 5 meetings (2.5 hours), 23 questions, seek budget 1500

Tokens are what the agent reads per question (estimated, see tokens/). Retrieved means that text holds the evidence for the right answer (for "not found" questions: claims no answer). It is an upper bound on accuracy, not accuracy.

| Way | Median tokens | p90 tokens | vs paste | Retrieved | 95% CI | Fits 200k context |
|---|---:|---:|---:|---:|---:|---:|
| paste | 47,966 | 47,966 | 1× | 100% | 86–100% | 100% |
| grep | 11,903 | 18,134 | 1/4 | 100% | 86–100% | 100% |
| seek | 1,481 | 1,495 | 1/32 | 100% | 86–100% | 100% |
| codec | 1,560 | 1,645 | 1/31 | 100% | 86–100% | 100% |
| codec-no-oracle | 3,041 | 3,056 | 1/16 | 100% | 86–100% | 100% |
| codec-per-session | 1,793 | 1,807 | 1/27 | 100% | 86–100% | 100% |
| codec-all-in | 5,960 | 5,974 | 1/8 | 100% | 86–100% | 100% |

Retrieved, by question kind:

| Kind | n | paste | grep | seek | codec | codec-no-oracle | codec-per-session | codec-all-in |
|---|---:|---:|---:|---:|---:|---:|---:|---:|
| current decision | 7 | 100% | 100% | 100% | 100% | 100% | 100% | 100% |
| exact quote | 1 | 100% | 100% | 100% | 100% | 100% | 100% | 100% |
| not found | 6 | 100% | 100% | 100% | 100% | 100% | 100% | 100% |
| when decided | 4 | 100% | 100% | 100% | 100% | 100% | 100% | 100% |
| who owns | 5 | 100% | 100% | 100% | 100% | 100% | 100% | 100% |

Keyframe: 1,560 tokens; 16 of 23 questions answered from it with no seek. Seek p99 7.2 ms (warm, in process). Writing digests costs about 8,335 tokens per meeting, once (the agent reads transcript.md and writes the digest). Folder: 159 KiB per hour of meetings.

Rows: codec = keyframe, plus seek only when the keyframe lacks the evidence (an oracle routing an agent cannot do; an upper bound). codec-no-oracle = keyframe + seek for every question. codec-per-session = seek + the keyframe spread over 5 questions per session. codec-all-in = codec-per-session + the digest cost spread over 2 questions per meeting. Retries and agent reasoning tokens are not counted.

