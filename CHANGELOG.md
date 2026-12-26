# Changelog

## [0.0.26](https://github.com/tanambam/locutorium/compare/v0.0.25...v0.0.26) (2026-12-26)


### Bug Fixes

* **bells:** the bell slows instead of stopping, and takes back an old Codex line ([#277](https://github.com/tanambam/locutorium/issues/277)) ([6fe76c7](https://github.com/tanambam/locutorium/commit/6fe76c7e6b3b731c86b78ff3c694320dcfecd915))

## [0.0.25](https://github.com/tanambam/locutorium/compare/v0.0.24...v0.0.25) (2026-12-25)


### Bug Fixes

* **bells:** a skipped courier, a named seat and a fresh Codex conversation all get their bell ([#275](https://github.com/tanambam/locutorium/issues/275)) ([9b24685](https://github.com/tanambam/locutorium/commit/9b24685229cc3e2fb5be411033f9ca35b9c2bfb4))

## [0.0.24](https://github.com/tanambam/locutorium/compare/v0.0.23...v0.0.24) (2026-12-21)


### Bug Fixes

* **listener:** a read ends the codex bell's hold ([#273](https://github.com/tanambam/locutorium/issues/273)) ([a23c113](https://github.com/tanambam/locutorium/commit/a23c113a55d8c346ca60eaac68feadc6352bfcc4))

## [0.0.23](https://github.com/tanambam/locutorium/compare/v0.0.22...v0.0.23) (2026-12-21)


### Features

* **listener:** a codex bell that queues the line in the agent's session ([#268](https://github.com/tanambam/locutorium/issues/268)) ([72c2f13](https://github.com/tanambam/locutorium/commit/72c2f137c293ace186bf43b02d1c0de60b0acc88))

## [0.0.22](https://github.com/tanambam/locutorium/compare/v0.0.21...v0.0.22) (2026-12-20)


### Features

* a bell that types nothing, for agents a background command can wake ([#265](https://github.com/tanambam/locutorium/issues/265)) ([ff18c7e](https://github.com/tanambam/locutorium/commit/ff18c7e3e6a4248af9e7e6c61ef287c739605d4a))

## [0.0.21](https://github.com/tanambam/locutorium/compare/v0.0.20...v0.0.21) (2026-12-20)


### Features

* **attend:** hold an agent's seat from outside its MCP server ([#263](https://github.com/tanambam/locutorium/issues/263)) ([8fca566](https://github.com/tanambam/locutorium/commit/8fca566c0a17aac88c392ff64f91a69abd4ac900))


### Bug Fixes

* **mcpserve:** the courier starts no MCP servers ([#261](https://github.com/tanambam/locutorium/issues/261)) ([40707a8](https://github.com/tanambam/locutorium/commit/40707a897301f895fe25c4a6b7898d3f8046bff3))

## [0.0.20](https://github.com/tdebasis/locutorium/compare/v0.0.19...v0.0.20) (2026-11-22)


### Bug Fixes

* the bell keeps a loss during its count, and loc start resolves localhost ([#233](https://github.com/tdebasis/locutorium/issues/233), [#188](https://github.com/tdebasis/locutorium/issues/188)) ([#255](https://github.com/tdebasis/locutorium/issues/255)) ([b451c87](https://github.com/tdebasis/locutorium/commit/b451c8728d8b77dd4c1fe467064729e4988e1e15))

## [0.0.19](https://github.com/tdebasis/locutorium/compare/v0.0.18...v0.0.19) (2026-11-16)


### Bug Fixes

* **mcpserve:** name the courier's model on every call ([#252](https://github.com/tdebasis/locutorium/issues/252)) ([34a71ef](https://github.com/tdebasis/locutorium/commit/34a71efdff4d0b43f56dfee461fdd86e423a1c36))

## [0.0.18](https://github.com/tdebasis/locutorium/compare/v0.0.17...v0.0.18) (2026-10-20)


### Bug Fixes

* **mcpserve:** the herdr bell rings any agent kind on herdr's state alone ([#247](https://github.com/tdebasis/locutorium/issues/247)) ([9c6f22f](https://github.com/tdebasis/locutorium/commit/9c6f22fa2ec4a19ef65ba18870c67efb8d2b6d61))
* neutral example for the herdr address ([#244](https://github.com/tdebasis/locutorium/issues/244)) ([8f60243](https://github.com/tdebasis/locutorium/commit/8f60243543c188ee5d6640cd0f2071396d29dfec))

## [0.0.17](https://github.com/tdebasis/locutorium/compare/v0.0.16...v0.0.17) (2026-10-16)


### Features

* **mcpserve:** a herdr listener that types the bell into a herdr agent ([#239](https://github.com/tdebasis/locutorium/issues/239)) ([68108bf](https://github.com/tdebasis/locutorium/commit/68108bf25fb5be884b2e3e9ff54cd8f0ae1a158e))
* **mcpserve:** the herdr bell's rang line names the state herdr reported ([#242](https://github.com/tdebasis/locutorium/issues/242)) ([4b4b3ab](https://github.com/tdebasis/locutorium/commit/4b4b3aba768ba1260145938412c90ace58bb562f))

## [0.0.16](https://github.com/tdebasis/locutorium/compare/v0.0.15...v0.0.16) (2026-10-14)


### Features

* **bell:** let a webhook receiver answer held ([#229](https://github.com/tdebasis/locutorium/issues/229)) ([c985f24](https://github.com/tdebasis/locutorium/commit/c985f240b4201113ce6d6cab3d6da02d87b2531e))


### Bug Fixes

* a crashed seat keeps its unread mail ([#235](https://github.com/tdebasis/locutorium/issues/235)) ([19bc8cf](https://github.com/tdebasis/locutorium/commit/19bc8cff728c8971f0bf5fcfa7abcf2e0502afda))
* **mcpserve:** a departing listener leaves a seat it no longer owns ([#232](https://github.com/tdebasis/locutorium/issues/232)) ([b21e1af](https://github.com/tdebasis/locutorium/commit/b21e1afe40e8d879cd787f2d4cec2e126c190131))
* **mcpserve:** a later bell try names the sender when the count allows it ([#227](https://github.com/tdebasis/locutorium/issues/227)) ([75ca587](https://github.com/tdebasis/locutorium/commit/75ca587b9711f560dd19b18eccb891368204742d))
* **mcpserve:** the courier bell rings only on a send its stream proves ([#237](https://github.com/tdebasis/locutorium/issues/237)) ([067cc23](https://github.com/tdebasis/locutorium/commit/067cc239790bc8119382eeb672b7def62eebb563))

## [0.0.15](https://github.com/tdebasis/locutorium/compare/v0.0.14...v0.0.15) (2026-10-11)


### Bug Fixes

* **deps:** bump the go group with 3 updates ([fb5007a](https://github.com/tdebasis/locutorium/commit/fb5007a61f114e960b04e0eff3e91583736f400b))

## [0.0.14](https://github.com/tdebasis/locutorium/compare/v0.0.13...v0.0.14) (2026-10-01)


### Features

* **mcp:** name the sender's house in the bell ([#211](https://github.com/tdebasis/locutorium/issues/211)) ([be409ac](https://github.com/tdebasis/locutorium/commit/be409ac6a56a752a8a49d152d17bffec5545942b))

## [0.0.13](https://github.com/tdebasis/locutorium/compare/v0.0.12...v0.0.13) (2026-09-30)


### Features

* **integrations:** add a Hermes Agent platform plugin ([#207](https://github.com/tdebasis/locutorium/issues/207)) ([d529a0a](https://github.com/tdebasis/locutorium/commit/d529a0a5888d820d3c84a5432318b576f37a8737))
* **mcp:** add a webhook listener type ([#205](https://github.com/tdebasis/locutorium/issues/205)) ([027a3fc](https://github.com/tdebasis/locutorium/commit/027a3fce6102316473f155a50d170b06e61bf9f0))

## [0.0.12](https://github.com/tdebasis/locutorium/compare/v0.0.11...v0.0.12) (2026-09-21)


### Bug Fixes

* **check-clean:** scan commit messages for forbidden vocabulary ([#195](https://github.com/tdebasis/locutorium/issues/195)) ([23700ec](https://github.com/tdebasis/locutorium/commit/23700ec29455d38f7e6ddcd37ca4f0914128d9b1)), closes [#185](https://github.com/tdebasis/locutorium/issues/185)
* **check-clean:** scan file paths, and state the binary limit ([#199](https://github.com/tdebasis/locutorium/issues/199)) ([9a80b18](https://github.com/tdebasis/locutorium/commit/9a80b187f0af379acedc0ea1317010c2c756923f)), closes [#185](https://github.com/tdebasis/locutorium/issues/185)
* **conformance:** make the callers honour the cleanliness gate ([#198](https://github.com/tdebasis/locutorium/issues/198)) ([d2b8bb2](https://github.com/tdebasis/locutorium/commit/d2b8bb2c41ccc3a894dfc8d216063de2063a0582)), closes [#186](https://github.com/tdebasis/locutorium/issues/186) [#197](https://github.com/tdebasis/locutorium/issues/197)

## [0.0.11](https://github.com/tdebasis/locutorium/compare/v0.0.10...v0.0.11) (2026-09-20)


### Bug Fixes

* **check-clean:** scan the commits a pull request adds ([#182](https://github.com/tdebasis/locutorium/issues/182)) ([1c761ed](https://github.com/tdebasis/locutorium/commit/1c761edf01e5e9876b81eb4748529ca1c364f65a))

## [0.0.10](https://github.com/tdebasis/locutorium/compare/v0.0.9...v0.0.10) (2026-09-20)


### Features

* **bell:** try three times while mail is unread, then give up ([#171](https://github.com/tdebasis/locutorium/issues/171)) ([8e0513b](https://github.com/tdebasis/locutorium/commit/8e0513bd7dda9dfa3339f44fa31513c10e640716))
* **registry:** list every registered agent from the ledger ([#167](https://github.com/tdebasis/locutorium/issues/167)) ([0db91f5](https://github.com/tdebasis/locutorium/commit/0db91f5f2b36efaec832b284b6a3db5ab5f84ad7))
* **status:** report a queue whose name the sweep cannot read ([#168](https://github.com/tdebasis/locutorium/issues/168)) ([7a897f3](https://github.com/tdebasis/locutorium/commit/7a897f313cf95903877a603ad6e5262b0791ff07))


### Bug Fixes

* **sweep:** report a queue with no row and never delete it ([#170](https://github.com/tdebasis/locutorium/issues/170)) ([2f6faef](https://github.com/tdebasis/locutorium/commit/2f6faef25e338223fcbd4db01bed12bc8ad104a4))

## [0.0.9](https://github.com/tdebasis/locutorium/compare/v0.0.8...v0.0.9) (2026-09-19)


### Features

* **status:** say whether a seat is attending ([#160](https://github.com/tdebasis/locutorium/issues/160)) ([2eaa9ef](https://github.com/tdebasis/locutorium/commit/2eaa9ef41bf2aab59e5508cab941c687c3a4a185))


### Bug Fixes

* **status:** count unread mail as the queue depth ([#164](https://github.com/tdebasis/locutorium/issues/164)) ([5928135](https://github.com/tdebasis/locutorium/commit/5928135e2915b8cdabb194618a53277d5f133bb2))

## [0.0.8](https://github.com/tdebasis/locutorium/compare/v0.0.7...v0.0.8) (2026-09-19)


### Bug Fixes

* **conformance:** apply the generic list together with the deployment list ([#157](https://github.com/tdebasis/locutorium/issues/157)) ([1ca330c](https://github.com/tdebasis/locutorium/commit/1ca330ca65b5bff8d114c009065f5e37bef22a31))

## [0.0.7](https://github.com/tdebasis/locutorium/compare/v0.0.6...v0.0.7) (2026-09-19)


### Features

* **cli:** add the unread verb, a count that a status line can trust ([#153](https://github.com/tdebasis/locutorium/issues/153)) ([4f80617](https://github.com/tdebasis/locutorium/commit/4f806173d5c6b57910ff4c01d5bc205ecb3af3c3))


### Bug Fixes

* **bell:** make a ring that the breaker suppressed later ([#152](https://github.com/tdebasis/locutorium/issues/152)) ([7f61a5d](https://github.com/tdebasis/locutorium/commit/7f61a5d93b7847e52d0e17dd591b8964be3d8124))
* **bell:** ring again after a busy pane refuses ([#150](https://github.com/tdebasis/locutorium/issues/150)) ([2748f63](https://github.com/tdebasis/locutorium/commit/2748f6314bfdb92fa89141d5f9f0347e2e7df2fa))
* **conformance:** isolate the tag-mode fixture from the real tags ([#128](https://github.com/tdebasis/locutorium/issues/128)) ([2f1a36b](https://github.com/tdebasis/locutorium/commit/2f1a36b74530ee2c8ff9ff004e955c991c6a7cd3))
* **daemon:** refuse a home with no config file, and sweep only the daemon's own broker ([#147](https://github.com/tdebasis/locutorium/issues/147)) ([4b765d5](https://github.com/tdebasis/locutorium/commit/4b765d5558aeea20ad0ac754cc54a31a5c87889f))
* **presence:** limit the sweep to instances in the ledger ([#140](https://github.com/tdebasis/locutorium/issues/140)) ([5f9fc0e](https://github.com/tdebasis/locutorium/commit/5f9fc0e2ec82a43f5dfb4c45e0508d69c61fb67c))

## [0.0.6](https://github.com/tdebasis/locutorium/compare/v0.0.5...v0.0.6) (2026-09-18)


### Features

* **bell:** name the wake courier after the sender ([#125](https://github.com/tdebasis/locutorium/issues/125)) ([57dfc74](https://github.com/tdebasis/locutorium/commit/57dfc748d60f28235d9f4af4ae9f645ea14c0d28))
* **config:** rename idle_window to idle_timeout ([#117](https://github.com/tdebasis/locutorium/issues/117)) ([00ad5c1](https://github.com/tdebasis/locutorium/commit/00ad5c1ceac8f75ba003d353f2b637d087e3c569))


### Bug Fixes

* **loc:** split the pid liveness probe by platform ([#119](https://github.com/tdebasis/locutorium/issues/119)) ([5cc2ab2](https://github.com/tdebasis/locutorium/commit/5cc2ab274100c503867a0ef59631a1d29422771b))
* **read:** release the in-flight message when a signal kills the read ([#121](https://github.com/tdebasis/locutorium/issues/121)) ([b551f76](https://github.com/tdebasis/locutorium/commit/b551f7663eb6e1d59d3c22eb9db3a6e06ec44def))

## [0.0.5](https://github.com/tdebasis/locutorium/compare/v0.0.4...v0.0.5) (2026-09-17)


### Bug Fixes

* **cli:** use the repository's fixture in a comment example ([#114](https://github.com/tdebasis/locutorium/issues/114)) ([58285af](https://github.com/tdebasis/locutorium/commit/58285af60f2a1e0788d97e67452e8f3c61faf798))

## [0.0.4](https://github.com/tdebasis/locutorium/compare/v0.0.3...v0.0.4) (2026-09-17)


### Features

* **cli:** add loc transcript to read the message log back ([#112](https://github.com/tdebasis/locutorium/issues/112)) ([414d954](https://github.com/tdebasis/locutorium/commit/414d9546362a5af3c652ca3fb2ca03057b47e844))
* **status:** report a failed bell from the message log ([#110](https://github.com/tdebasis/locutorium/issues/110)) ([f7fc43e](https://github.com/tdebasis/locutorium/commit/f7fc43ee0ef66fcea2ea5c3cb37f1229fc7566da))

## [0.0.3](https://github.com/tdebasis/locutorium/compare/v0.0.2...v0.0.3) (2026-09-17)


### Features

* **log:** release the event log and the test guard ([#108](https://github.com/tdebasis/locutorium/issues/108)) ([c435933](https://github.com/tdebasis/locutorium/commit/c4359335d3a53ef1709826a7fc6ee7ccf73baba7))

## [0.0.2](https://github.com/tdebasis/locutorium/compare/v0.0.1...v0.0.2) (2026-09-16)


### Bug Fixes

* **conformance:** skip a worktree pointer in the clean check, and install from a tag in the suite ([#98](https://github.com/tdebasis/locutorium/issues/98)) ([af31c08](https://github.com/tdebasis/locutorium/commit/af31c0829d83b410f0616247aea18f256436c6de))

## 0.0.1 (2026-09-16)


### Features

* **install:** build the newest release tag by default ([#95](https://github.com/tdebasis/locutorium/issues/95)) ([88d991b](https://github.com/tdebasis/locutorium/commit/88d991b9a1fb0c7d886c7493a2624791ce0ad361))
