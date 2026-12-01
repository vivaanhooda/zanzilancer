# AuthzBugBench

Published authorization bugs, reproduced on the exact vulnerable and fixed engine versions. Only bugs that are fixed and public belong here.

`stage0/` holds the first three: CVE-2026-33729 (OpenFGA cache key), GHSA-9m7r-g8hg-x3vr (SpiceDB LookupResources) and CVE-2024-31452 (OpenFGA exclusion with cycles). Each folder has a README with the mechanism, a `run.sh` that replays the bug against local containers, the test unit and the raw logs. `stage0/k2_memo.md` records which oracles catch which bug, and `stage0/s_to_v.md` checks every other advisory in the seed set against its primary source.
