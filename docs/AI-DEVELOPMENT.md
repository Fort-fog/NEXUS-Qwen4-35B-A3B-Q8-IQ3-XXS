# AI development record

## Model attribution

- Original NEXUS development: **Qwen4-35B-A3B Q8**, API label `qwen4-35b-a3b-q8` (operator confirmation and project journal).
- Final admin repair: **Qwen4-35B-A3B UD-IQ3_XXS**, reported response model `qwen4-35b-a3b-ud-iq3_xxs` in 66 model calls from an intermediate session log. The request label still said `qwen4-35b-a3b-q8`; it must not be interpreted as the actual repair quantization.
- Intermediate repair steps 010–014 are separate from the original development and final Q3 run. No unverified model attribution is assigned to each of them here.

## Environment and settings

| Item | Q8 development profile | Q3 final repair profile |
|---|---|---|
| Runtime | Strata HIP 0.1.74 | Strata HIP 0.1.76 observed |
| Context | 131072 tokens (128 Ki tokens / 130K label) | 131072 tokens |
| Reasoning | high | CLI high; exact effective engine settings not independently verified |
| Quantization | Q8 | UD-IQ3_XXS |
| PLE | Q8_0 profile | Q8_0 candidate profile |
| GPU | RX 7800 XT 16 GB | same |
| CPU / RAM | Ryzen 7 5700X / 64 GB | same |
| Vision | not used in original development, per operator | available; some images observed, complete end-to-end visual perception not established |

The recorded Q8 Vision profile (prepared later, not proof of original run settings) uses FP16 KV, 1536 MiB VRAM reserve, MTP spec 4, spec-min-p 0.5, high reasoning. Q3 Vision candidate: PLE Q8_0, CPU BF16 vision, 1024 visual tokens, 8 threads. Exact live Q3 argv, sampling and weight hashes were not independently captured for the entire repair. These are recorded profiles, not downloadable model weights or a reproducibility guarantee.

## Original development run (Q8)

| Metric | Recorded value |
|---|---:|
| Elapsed | 9 h 13 m 27 s |
| Completed plan stages | 9/9 |
| Dispatcher checks | 26/26 |
| Native sessions | 10 |
| Context rotations | 14 |
| Kraken events | 44 |
| Initial accepted source | `bac5a3ea4ccc41bf49c044b4d5a1352808986a1f` |

NIGHTHAND is a FreeHand-derived harness with Bash tools, native session archives, rotation without model-generated summaries, Ticket and Git-backed stage tracking. Tested harness revision: `a2346dc69fdd06fb1a0351f4ed13ec58f7d6479b` (Fort-fog/nighthand, planned-git). The 82 selected harness tests and MINI-TEST are distinct from NEXUS application tests.

## Final repair run (Q3, step-015)

| Metric | Recorded value |
|---|---:|
| Elapsed | 89 m 5.247 s |
| Dispatcher result | step-015 OK; exit 0 |
| Admin E2E | 71 checks passed |
| Final visual captures | 38/38 |
| Race test | exit 0; reported 656 s |
| Reported final visual issues | 0 overflow; 0 console/page errors; 0 failed requests |
| Final context | 67.6K / 131.1K |
| Reported session input | ~11.0M tokens, 99% cached |
| Reported session output | ~134.8K tokens |
| Accepted source | `4fa5b9a41c1b67ee564a8e6b1dd2a16de18f7c16` |

The repair targeted the existing admin shell, navigation and login layout; it did not create the entire store. The final run had earlier failed race attempts and later recorded a successful one. Capture counts and test results come from the operator's terminal journal. Browser geometry and screenshot evidence do not guarantee that all interactions passed. The operator subsequently confirmed the site felt responsive and the controls worked in manual testing.

### Observed Q3 monitor snapshot (not a controlled benchmark)

- 103 requests, 101 with prompt reuse; 83,707 output tokens at snapshot time.
- Decode average 85.1 tok/s (69.5–113.5); prefill average 687 tok/s.
- 111,990 newly read prompt tokens; 6,168,999 reused (98.22%).
- VRAM 14.4/16 GB; RAM 27.7/63 GB; 4,172 cached experts.

A historical Q8 snapshot reported 49.4 tok/s average decode. Engine versions, cache conditions, tasks and time windows differ; no controlled Q8/Q3 speed or quality comparison is claimed.

## Evidence boundaries

Source: operator's development and terminal logs summarized in the project journal; actual supplied source tarball verified separately. No raw private transcripts, session state, weights, account tokens or live database are included. Independent syntax/format checks were completed; a fresh full Go test run in the audit environment was blocked by Go 1.23.2 vs required 1.27.4. All original reported test outcomes remain attributed to the operator run.
