## 20 meetings (10 hours), 42 questions, seek budget 1500

Tokens are what the agent reads per question (estimated, see tokens/). Retrieved means that text holds the evidence for the right answer (for "not found" questions: claims no answer). It is an upper bound on accuracy, not accuracy.

| Way | Median tokens | p90 tokens | vs paste | Retrieved | 95% CI | Fits 200k context |
|---|---:|---:|---:|---:|---:|---:|
| paste | 193,200 | 193,200 | 1× | 100% | 92–100% | 100% |
| grep | 23,567 | 55,123 | 1/8 | 100% | 92–100% | 100% |
| seek | 1,486 | 1,495 | 1/130 | 100% | 92–100% | 100% |
| codec | 1,884 | 3,376 | 1/103 | 100% | 92–100% | 100% |
| codec-no-oracle | 3,370 | 3,379 | 1/57 | 100% | 92–100% | 100% |
| codec-per-session | 1,862 | 1,871 | 1/104 | 100% | 92–100% | 100% |
| codec-all-in | 6,117 | 6,126 | 1/32 | 100% | 92–100% | 100% |

Retrieved, by question kind:

| Kind | n | paste | grep | seek | codec | codec-no-oracle | codec-per-session | codec-all-in |
|---|---:|---:|---:|---:|---:|---:|---:|---:|
| current decision | 15 | 100% | 100% | 100% | 100% | 100% | 100% | 100% |
| exact quote | 4 | 100% | 100% | 100% | 100% | 100% | 100% | 100% |
| not found | 6 | 100% | 100% | 100% | 100% | 100% | 100% | 100% |
| when decided | 14 | 100% | 100% | 100% | 100% | 100% | 100% | 100% |
| who owns | 3 | 100% | 100% | 100% | 100% | 100% | 100% | 100% |

Keyframe: 1,884 tokens; 23 of 42 questions answered from it with no seek. Seek p99 12.7 ms (warm, in process). Writing digests costs about 8,511 tokens per meeting, once (the agent reads transcript.md and writes the digest). Folder: 165 KiB per hour of meetings.

Rows: codec = keyframe, plus seek only when the keyframe lacks the evidence (an oracle routing an agent cannot do; an upper bound). codec-no-oracle = keyframe + seek for every question. codec-per-session = seek + the keyframe spread over 5 questions per session. codec-all-in = codec-per-session + the digest cost spread over 2 questions per meeting. Retries and agent reasoning tokens are not counted.

