## 40 meetings (20 hours), 61 questions, seek budget 1500

Tokens are what the agent reads per question (estimated, see tokens/). Retrieved means that text holds the evidence for the right answer (for "not found" questions: claims no answer). It is an upper bound on accuracy, not accuracy.

| Way | Median tokens | p90 tokens | vs paste | Retrieved | 95% CI | Fits 200k context |
|---|---:|---:|---:|---:|---:|---:|
| paste | 382,422 | 382,422 | 1× | 100% | 94–100% | 0% |
| grep | 52,880 | 101,988 | 1/7 | 100% | 94–100% | 100% |
| seek | 1,489 | 1,497 | 1/257 | 100% | 94–100% | 100% |
| codec | 1,964 | 3,378 | 1/195 | 100% | 94–100% | 100% |
| codec-no-oracle | 3,373 | 3,379 | 1/113 | 100% | 94–100% | 100% |
| codec-per-session | 1,865 | 1,873 | 1/205 | 100% | 94–100% | 100% |
| codec-all-in | 6,092 | 6,100 | 1/63 | 100% | 94–100% | 100% |

Retrieved, by question kind:

| Kind | n | paste | grep | seek | codec | codec-no-oracle | codec-per-session | codec-all-in |
|---|---:|---:|---:|---:|---:|---:|---:|---:|
| current decision | 15 | 100% | 100% | 100% | 100% | 100% | 100% | 100% |
| exact quote | 9 | 100% | 100% | 100% | 100% | 100% | 100% | 100% |
| not found | 6 | 100% | 100% | 100% | 100% | 100% | 100% | 100% |
| when decided | 27 | 100% | 100% | 100% | 100% | 100% | 100% | 100% |
| who owns | 4 | 100% | 100% | 100% | 100% | 100% | 100% | 100% |

Keyframe: 1,883 tokens; 30 of 61 questions answered from it with no seek. Seek p99 15.0 ms (warm, in process). Writing digests costs about 8,454 tokens per meeting, once (the agent reads transcript.md and writes the digest). Folder: 167 KiB per hour of meetings.

Rows: codec = keyframe, plus seek only when the keyframe lacks the evidence (an oracle routing an agent cannot do; an upper bound). codec-no-oracle = keyframe + seek for every question. codec-per-session = seek + the keyframe spread over 5 questions per session. codec-all-in = codec-per-session + the digest cost spread over 2 questions per meeting. Retries and agent reasoning tokens are not counted.

