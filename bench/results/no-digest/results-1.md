## 1 meeting (0.5 hours), 9 questions, seek budget 1500, no digests (seek reads transcripts and outlines only)

Tokens are what the agent reads per question (estimated, see tokens/). Retrieved means that text holds the evidence for the right answer (for "not found" questions: claims no answer). It is an upper bound on accuracy, not accuracy.

| Way | Median tokens | p90 tokens | vs paste | Retrieved | 95% CI | Fits 200k context |
|---|---:|---:|---:|---:|---:|---:|
| paste | 9,386 | 9,386 | 1× | 100% | 70–100% | 100% |
| grep | 0 | 6,070 | - | 100% | 70–100% | 100% |
| seek | 84 | 1,493 | 1/112 | 67% | 35–88% | 100% |
| codec | 216 | 1,625 | 1/43 | 67% | 35–88% | 100% |
| codec-no-oracle | 216 | 1,625 | 1/43 | 67% | 35–88% | 100% |
| codec-per-session | 110 | 1,519 | 1/85 | 67% | 35–88% | 100% |
| codec-all-in | 110 | 1,519 | 1/85 | 67% | 35–88% | 100% |

Retrieved, by question kind:

| Kind | n | paste | grep | seek | codec | codec-no-oracle | codec-per-session | codec-all-in |
|---|---:|---:|---:|---:|---:|---:|---:|---:|
| current decision | 2 | 100% | 100% | 0% | 0% | 0% | 0% | 0% |
| not found | 6 | 100% | 100% | 100% | 100% | 100% | 100% | 100% |
| when decided | 1 | 100% | 100% | 0% | 0% | 0% | 0% | 0% |

Keyframe: 131 tokens; 0 of 9 questions answered from it with no seek. Seek p99 5.7 ms (warm, in process). Writing digests costs about 0 tokens per meeting, once (the agent reads transcript.md and writes the digest). Folder: 146 KiB per hour of meetings.

Rows: codec = keyframe, plus seek only when the keyframe lacks the evidence (an oracle routing an agent cannot do; an upper bound). codec-no-oracle = keyframe + seek for every question. codec-per-session = seek + the keyframe spread over 5 questions per session. codec-all-in = codec-per-session + the digest cost spread over 2 questions per meeting. Retries and agent reasoning tokens are not counted.

