## 40 meetings (20 hours), 61 questions, seek budget 1500, no digests (seek reads transcripts and outlines only)

Tokens are what the agent reads per question (estimated, see tokens/). Retrieved means that text holds the evidence for the right answer (for "not found" questions: claims no answer). It is an upper bound on accuracy, not accuracy.

| Way | Median tokens | p90 tokens | vs paste | Retrieved | 95% CI | Fits 200k context |
|---|---:|---:|---:|---:|---:|---:|
| paste | 382,422 | 382,422 | 1× | 100% | 94–100% | 0% |
| grep | 52,880 | 101,988 | 1/7 | 100% | 94–100% | 100% |
| seek | 1,489 | 1,498 | 1/257 | 57% | 45–69% | 100% |
| codec | 1,791 | 1,799 | 1/214 | 57% | 45–69% | 100% |
| codec-no-oracle | 1,791 | 1,799 | 1/214 | 57% | 45–69% | 100% |
| codec-per-session | 1,549 | 1,558 | 1/247 | 57% | 45–69% | 100% |
| codec-all-in | 1,549 | 1,558 | 1/247 | 57% | 45–69% | 100% |

Retrieved, by question kind:

| Kind | n | paste | grep | seek | codec | codec-no-oracle | codec-per-session | codec-all-in |
|---|---:|---:|---:|---:|---:|---:|---:|---:|
| current decision | 15 | 100% | 100% | 7% | 7% | 7% | 7% | 7% |
| exact quote | 9 | 100% | 100% | 100% | 100% | 100% | 100% | 100% |
| not found | 6 | 100% | 100% | 100% | 100% | 100% | 100% | 100% |
| when decided | 27 | 100% | 100% | 56% | 56% | 56% | 56% | 56% |
| who owns | 4 | 100% | 100% | 100% | 100% | 100% | 100% | 100% |

Keyframe: 302 tokens; 0 of 61 questions answered from it with no seek. Seek p99 14.5 ms (warm, in process). Writing digests costs about 0 tokens per meeting, once (the agent reads transcript.md and writes the digest). Folder: 145 KiB per hour of meetings.

Rows: codec = keyframe, plus seek only when the keyframe lacks the evidence (an oracle routing an agent cannot do; an upper bound). codec-no-oracle = keyframe + seek for every question. codec-per-session = seek + the keyframe spread over 5 questions per session. codec-all-in = codec-per-session + the digest cost spread over 2 questions per meeting. Retries and agent reasoning tokens are not counted.

