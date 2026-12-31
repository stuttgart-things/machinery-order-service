# [0.45.0](https://github.com/stuttgart-things/machinery-order-service/compare/v0.44.0...v0.45.0) (2026-12-31)


### Features

* **lifetime:** rules by order parameters ([f1701a2](https://github.com/stuttgart-things/machinery-order-service/commit/f1701a284ad11cdd89937ee0d0bd50405d177278))

# [0.44.0](https://github.com/stuttgart-things/machinery-order-service/compare/v0.43.0...v0.44.0) (2026-12-30)


### Features

* **api:** list the orders of the caller's teams (?team=true) ([#132](https://github.com/stuttgart-things/machinery-order-service/issues/132)) ([d1fe5c8](https://github.com/stuttgart-things/machinery-order-service/commit/d1fe5c8da2c64e0c55277d3cd1f7c76bc5dbfd08))

# [0.43.0](https://github.com/stuttgart-things/machinery-order-service/compare/v0.42.0...v0.43.0) (2026-12-30)


### Features

* orders wait for capacity (ADR 0010, step 1) ([#131](https://github.com/stuttgart-things/machinery-order-service/issues/131)) ([b4ed9d6](https://github.com/stuttgart-things/machinery-order-service/commit/b4ed9d6297a23ec858212697e119919cc3e30f34))

# [0.42.0](https://github.com/stuttgart-things/machinery-order-service/compare/v0.41.0...v0.42.0) (2026-12-27)


### Features

* **controller:** poll a Ready order faster for 10 minutes, READY_POLL_INTERVAL ([#126](https://github.com/stuttgart-things/machinery-order-service/issues/126)) ([8ca4a01](https://github.com/stuttgart-things/machinery-order-service/commit/8ca4a010d8f1afa32f00c05f7a551f6718b6705c)), closes [#125](https://github.com/stuttgart-things/machinery-order-service/issues/125)

# [0.41.0](https://github.com/stuttgart-things/machinery-order-service/compare/v0.40.0...v0.41.0) (2026-12-21)


### Bug Fixes

* **change:** a VM's disk never shrinks (ADR 0009) ([#120](https://github.com/stuttgart-things/machinery-order-service/issues/120)) ([8338da7](https://github.com/stuttgart-things/machinery-order-service/commit/8338da76bb4e44c6dbbd28c38ea1937706c777aa))


### Features

* **notify:** tag every message with order=<id> ([#121](https://github.com/stuttgart-things/machinery-order-service/issues/121)) ([f76811b](https://github.com/stuttgart-things/machinery-order-service/commit/f76811b242ef1eab945f2c3aa289f2ea504d4bf0)), closes [stuttgart-things/sthings-backstage#330](https://github.com/stuttgart-things/sthings-backstage/issues/330) [homerun2-backstage-catcher#6](https://github.com/homerun2-backstage-catcher/issues/6)

# [0.40.0](https://github.com/stuttgart-things/machinery-order-service/compare/v0.39.1...v0.40.0) (2026-12-21)


### Features

* **change:** VM resize run for a change (ADR 0009) ([#119](https://github.com/stuttgart-things/machinery-order-service/issues/119)) ([e02f3c3](https://github.com/stuttgart-things/machinery-order-service/commit/e02f3c3513ada77ccff8395db29cba820a6cfb3f)), closes [#116](https://github.com/stuttgart-things/machinery-order-service/issues/116)

## [0.39.1](https://github.com/stuttgart-things/machinery-order-service/compare/v0.39.0...v0.39.1) (2026-12-20)


### Bug Fixes

* **lifetime:** acceptance findings from LabUL ([#117](https://github.com/stuttgart-things/machinery-order-service/issues/117)) ([#118](https://github.com/stuttgart-things/machinery-order-service/issues/118)) ([8787fab](https://github.com/stuttgart-things/machinery-order-service/commit/8787fab5a10e09fead08546510f45279403ca923))

# [0.39.0](https://github.com/stuttgart-things/machinery-order-service/compare/v0.38.0...v0.39.0) (2026-12-20)


### Features

* change an order (ADR 0009, [#67](https://github.com/stuttgart-things/machinery-order-service/issues/67)) ([#111](https://github.com/stuttgart-things/machinery-order-service/issues/111)) ([d6327c3](https://github.com/stuttgart-things/machinery-order-service/commit/d6327c3e3b8d15e9ac4cbb5de913a48dfabf68f6))

# [0.38.0](https://github.com/stuttgart-things/machinery-order-service/compare/v0.37.1...v0.38.0) (2026-12-20)


### Features

* **lifetime:** order lifetime with policy, warning, extend and reminder ([#30](https://github.com/stuttgart-things/machinery-order-service/issues/30)) ([#110](https://github.com/stuttgart-things/machinery-order-service/issues/110)) ([0a1cc34](https://github.com/stuttgart-things/machinery-order-service/commit/0a1cc34dec9a9030f76645f78e90bc136ae7553a))

## [0.37.1](https://github.com/stuttgart-things/machinery-order-service/compare/v0.37.0...v0.37.1) (2026-12-20)


### Bug Fixes

* **api:** auto-merge refusals name the approver path ([#101](https://github.com/stuttgart-things/machinery-order-service/issues/101)) ([#115](https://github.com/stuttgart-things/machinery-order-service/issues/115)) ([7cb12b8](https://github.com/stuttgart-things/machinery-order-service/commit/7cb12b830c39e0226e4b03d25a3457f0234bb785)), closes [#103](https://github.com/stuttgart-things/machinery-order-service/issues/103)

# [0.37.0](https://github.com/stuttgart-things/machinery-order-service/compare/v0.36.0...v0.37.0) (2026-12-20)


### Features

* **notify:** Cancelled message, approval waits settle ([#113](https://github.com/stuttgart-things/machinery-order-service/issues/113)) ([#114](https://github.com/stuttgart-things/machinery-order-service/issues/114)) ([e149e2f](https://github.com/stuttgart-things/machinery-order-service/commit/e149e2f42c6f3e917bf66590acb524796192d78f))

# [0.36.0](https://github.com/stuttgart-things/machinery-order-service/compare/v0.35.0...v0.36.0) (2026-12-19)


### Features

* **intake:** who may name which clusters in an order ([#106](https://github.com/stuttgart-things/machinery-order-service/issues/106)) ([#108](https://github.com/stuttgart-things/machinery-order-service/issues/108)) ([1e3b2a4](https://github.com/stuttgart-things/machinery-order-service/commit/1e3b2a43b74c257412ca02b54c74dfc7e38cbd8c))

# [0.35.0](https://github.com/stuttgart-things/machinery-order-service/compare/v0.34.2...v0.35.0) (2026-12-18)


### Features

* **approval:** selfApproval on approval rules ([#107](https://github.com/stuttgart-things/machinery-order-service/issues/107)) ([17f8eae](https://github.com/stuttgart-things/machinery-order-service/commit/17f8eae38ffa8ba287a60dab89b64db392b29537))

## [0.34.2](https://github.com/stuttgart-things/machinery-order-service/compare/v0.34.1...v0.34.2) (2026-12-16)


### Bug Fixes

* **notify:** no duplicate order messages from notes and restored Orders ([#98](https://github.com/stuttgart-things/machinery-order-service/issues/98), [#100](https://github.com/stuttgart-things/machinery-order-service/issues/100)) ([#105](https://github.com/stuttgart-things/machinery-order-service/issues/105)) ([2031a82](https://github.com/stuttgart-things/machinery-order-service/commit/2031a823a05e529a476cff885957d87ab97c87bd))

## [0.34.1](https://github.com/stuttgart-things/machinery-order-service/compare/v0.34.0...v0.34.1) (2026-12-16)


### Bug Fixes

* **approval:** teardown message names the approval, a rejected teardown is info ([#101](https://github.com/stuttgart-things/machinery-order-service/issues/101)) ([#104](https://github.com/stuttgart-things/machinery-order-service/issues/104)) ([2632835](https://github.com/stuttgart-things/machinery-order-service/commit/2632835b90281fd8d14f13462b35b4783b710f0e))

# [0.34.0](https://github.com/stuttgart-things/machinery-order-service/compare/v0.33.2...v0.34.0) (2026-12-15)


### Features

* **approval:** approve or reject teardowns through the API ([#101](https://github.com/stuttgart-things/machinery-order-service/issues/101)) ([#103](https://github.com/stuttgart-things/machinery-order-service/issues/103)) ([4286f69](https://github.com/stuttgart-things/machinery-order-service/commit/4286f69abb95073502d990baa2c60ba4a1d7fa2c))

## [0.33.2](https://github.com/stuttgart-things/machinery-order-service/compare/v0.33.1...v0.33.2) (2026-12-15)


### Bug Fixes

* **render:** render with notify=false, no second homerun pitch per order ([#102](https://github.com/stuttgart-things/machinery-order-service/issues/102)) ([4cb65ef](https://github.com/stuttgart-things/machinery-order-service/commit/4cb65ef5d061d1f7cc594c9ff957893532e43df5)), closes [stuttgart-things#5362](https://github.com/stuttgart-things/issues/5362)

## [0.33.1](https://github.com/stuttgart-things/machinery-order-service/compare/v0.33.0...v0.33.1) (2026-12-14)


### Bug Fixes

* **ci:** stable TestServe, queued releases, lint gate ([#95](https://github.com/stuttgart-things/machinery-order-service/issues/95), [#96](https://github.com/stuttgart-things/machinery-order-service/issues/96), [#97](https://github.com/stuttgart-things/machinery-order-service/issues/97)) ([#99](https://github.com/stuttgart-things/machinery-order-service/issues/99)) ([e7fd1e4](https://github.com/stuttgart-things/machinery-order-service/commit/e7fd1e46b92dc96fe0af6e25efdcf2c52be16e92))

# [0.33.0](https://github.com/stuttgart-things/machinery-order-service/compare/v0.32.0...v0.33.0) (2026-12-14)


### Features

* **capabilities:** refuse an environmentConfig without a matching EnvironmentConfig (stuttgart-things[#4935](https://github.com/stuttgart-things/machinery-order-service/issues/4935)) ([#87](https://github.com/stuttgart-things/machinery-order-service/issues/87)) ([72583f6](https://github.com/stuttgart-things/machinery-order-service/commit/72583f645422b3810d2eb8a6a9220869ed38a268))

# [0.32.0](https://github.com/stuttgart-things/machinery-order-service/compare/v0.31.0...v0.32.0) (2026-12-13)


### Features

* **api:** order_id, until_phases and send_initial on the REST watch ([#90](https://github.com/stuttgart-things/machinery-order-service/issues/90)) ([#92](https://github.com/stuttgart-things/machinery-order-service/issues/92)) ([b0956c7](https://github.com/stuttgart-things/machinery-order-service/commit/b0956c78d1dacd5d813a9ac186c0e8bbc9fd069d))

# [0.31.0](https://github.com/stuttgart-things/machinery-order-service/compare/v0.30.1...v0.31.0) (2026-12-13)


### Features

* **api:** approve or reject an order through the API ([#65](https://github.com/stuttgart-things/machinery-order-service/issues/65)) ([#91](https://github.com/stuttgart-things/machinery-order-service/issues/91)) ([d986972](https://github.com/stuttgart-things/machinery-order-service/commit/d986972d15872a0c408663d4b67f8e0786ed8db3))

## [0.30.1](https://github.com/stuttgart-things/machinery-order-service/compare/v0.30.0...v0.30.1) (2026-12-13)


### Bug Fixes

* **controller:** reset a Ready order's message after a machinery error ([#94](https://github.com/stuttgart-things/machinery-order-service/issues/94)) ([9020898](https://github.com/stuttgart-things/machinery-order-service/commit/902089816030d4e5ebdffd9a66a508700594a2ff)), closes [#93](https://github.com/stuttgart-things/machinery-order-service/issues/93)

# [0.30.0](https://github.com/stuttgart-things/machinery-order-service/compare/v0.29.0...v0.30.0) (2026-12-12)


### Features

* **usage:** .params with the parameters the template was rendered with ([#89](https://github.com/stuttgart-things/machinery-order-service/issues/89)) ([9a5cd13](https://github.com/stuttgart-things/machinery-order-service/commit/9a5cd1308bf79b867c5c8ab0beee35d87503d382)), closes [#205](https://github.com/stuttgart-things/machinery-order-service/issues/205)

# [0.29.0](https://github.com/stuttgart-things/machinery-order-service/compare/v0.28.0...v0.29.0) (2026-12-10)


### Features

* **usage:** .order.ownerKind and .order.ownerName for templates ([#82](https://github.com/stuttgart-things/machinery-order-service/issues/82)) ([#86](https://github.com/stuttgart-things/machinery-order-service/issues/86)) ([e50da47](https://github.com/stuttgart-things/machinery-order-service/commit/e50da47ca78c0996a0ed3e8cf22d04e7d2aa5cac)), closes [crossplane-configurations#596](https://github.com/crossplane-configurations/issues/596)

# [0.28.0](https://github.com/stuttgart-things/machinery-order-service/compare/v0.27.0...v0.28.0) (2026-12-10)


### Features

* **usage:** user-facing and platform-facing usage parts, filtered by role ([#81](https://github.com/stuttgart-things/machinery-order-service/issues/81)) ([#83](https://github.com/stuttgart-things/machinery-order-service/issues/83)) ([6121c2d](https://github.com/stuttgart-things/machinery-order-service/commit/6121c2de1b34cb265f63e6140d0c8e09b2257a61)), closes [claim-machinery-api#200](https://github.com/claim-machinery-api/issues/200)

# [0.27.0](https://github.com/stuttgart-things/machinery-order-service/compare/v0.26.0...v0.27.0) (2026-12-10)


### Features

* **usage:** parts in status.usage, rendered as Markdown in the UI ([#72](https://github.com/stuttgart-things/machinery-order-service/issues/72)) ([#79](https://github.com/stuttgart-things/machinery-order-service/issues/79)) ([4fa09d5](https://github.com/stuttgart-things/machinery-order-service/commit/4fa09d50cea30c0b36da413d4cf3be7126b1d5ae))

# [0.26.0](https://github.com/stuttgart-things/machinery-order-service/compare/v0.25.0...v0.26.0) (2026-12-10)


### Features

* **usage:** template part from ClaimTemplate spec.usage ([#72](https://github.com/stuttgart-things/machinery-order-service/issues/72)) ([#77](https://github.com/stuttgart-things/machinery-order-service/issues/77)) ([3f8502f](https://github.com/stuttgart-things/machinery-order-service/commit/3f8502fa9ab2b7d4a26234dce3648e277319613b)), closes [claim-machinery-api#198](https://github.com/claim-machinery-api/issues/198)

# [0.25.0](https://github.com/stuttgart-things/machinery-order-service/compare/v0.24.0...v0.25.0) (2026-12-10)


### Features

* **inbox:** order messages per user and group, Mine / Group / All ([#73](https://github.com/stuttgart-things/machinery-order-service/issues/73)) ([#76](https://github.com/stuttgart-things/machinery-order-service/issues/76)) ([5f19e2a](https://github.com/stuttgart-things/machinery-order-service/commit/5f19e2a494b4b719269ba3088a90b91473022f41)), closes [#72](https://github.com/stuttgart-things/machinery-order-service/issues/72)

# [0.24.0](https://github.com/stuttgart-things/machinery-order-service/compare/v0.23.0...v0.24.0) (2026-12-09)


### Features

* **usage:** status.usage, how to use what an order built ([#72](https://github.com/stuttgart-things/machinery-order-service/issues/72)) ([#75](https://github.com/stuttgart-things/machinery-order-service/issues/75)) ([6b5a630](https://github.com/stuttgart-things/machinery-order-service/commit/6b5a63072f7eeb33e19586aec4f1e33ba9bf372c)), closes [claim-machinery-api#198](https://github.com/claim-machinery-api/issues/198)

# [0.23.0](https://github.com/stuttgart-things/machinery-order-service/compare/v0.22.0...v0.23.0) (2026-12-09)


### Features

* **notify:** homerun2 message per order phase change ([#72](https://github.com/stuttgart-things/machinery-order-service/issues/72)) ([#74](https://github.com/stuttgart-things/machinery-order-service/issues/74)) ([8ae9cd0](https://github.com/stuttgart-things/machinery-order-service/commit/8ae9cd0ac7ea8eb49bf8223377e4b4e68bb13288))

# [0.22.0](https://github.com/stuttgart-things/machinery-order-service/compare/v0.21.0...v0.22.0) (2026-12-09)


### Features

* **web:** a phase passed in one step shows as skipped, not still to come ([#70](https://github.com/stuttgart-things/machinery-order-service/issues/70)) ([#71](https://github.com/stuttgart-things/machinery-order-service/issues/71)) ([fd2ede7](https://github.com/stuttgart-things/machinery-order-service/commit/fd2ede7fe4131682dedf0746e97953136908ba03))

# [0.21.0](https://github.com/stuttgart-things/machinery-order-service/compare/v0.20.1...v0.21.0) (2026-12-05)


### Features

* **placement:** the service places orders that name no management cluster ([#66](https://github.com/stuttgart-things/machinery-order-service/issues/66)) ([#68](https://github.com/stuttgart-things/machinery-order-service/issues/68)) ([6c9e987](https://github.com/stuttgart-things/machinery-order-service/commit/6c9e9876e63dbda81cec66f0e19fbb041524a624))

## [0.20.1](https://github.com/stuttgart-things/machinery-order-service/compare/v0.20.0...v0.20.1) (2026-12-03)


### Bug Fixes

* **intake:** the XR kind in the order's file name, a VM and a bucket of the same name side by side ([#38](https://github.com/stuttgart-things/machinery-order-service/issues/38)) ([#63](https://github.com/stuttgart-things/machinery-order-service/issues/63)) ([cba01e4](https://github.com/stuttgart-things/machinery-order-service/commit/cba01e465d3ae2535535166d44ff90f5b0050d3b))

# [0.20.0](https://github.com/stuttgart-things/machinery-order-service/compare/v0.19.1...v0.20.0) (2026-12-02)


### Features

* **api:** template catalog through the order service (GET /api/v1/templates) ([#51](https://github.com/stuttgart-things/machinery-order-service/issues/51)) ([#61](https://github.com/stuttgart-things/machinery-order-service/issues/61)) ([bf3d5ee](https://github.com/stuttgart-things/machinery-order-service/commit/bf3d5eebfbbc4cecf5af3e206806da99bdedfe69)), closes [#38](https://github.com/stuttgart-things/machinery-order-service/issues/38)

## [0.19.1](https://github.com/stuttgart-things/machinery-order-service/compare/v0.19.0...v0.19.1) (2026-12-01)


### Bug Fixes

* **automerge:** only the newest run per check name counts, cancelled waits ([#59](https://github.com/stuttgart-things/machinery-order-service/issues/59)) ([#60](https://github.com/stuttgart-things/machinery-order-service/issues/60)) ([80caddd](https://github.com/stuttgart-things/machinery-order-service/commit/80caddda2a6c8202b946e37fbe5ddd77f3e07108))

# [0.19.0](https://github.com/stuttgart-things/machinery-order-service/compare/v0.18.0...v0.19.0) (2026-11-30)


### Features

* **auth:** retire the backstage-beta- prefix, a team role never maps onto an unlock or explicit role group ([#58](https://github.com/stuttgart-things/machinery-order-service/issues/58)) ([4ed4673](https://github.com/stuttgart-things/machinery-order-service/commit/4ed4673aa14db36adb32f0062d5c36654f3ed334))

# [0.18.0](https://github.com/stuttgart-things/machinery-order-service/compare/v0.17.2...v0.18.0) (2026-11-30)


### Features

* **sync:** owner and adopted-by from the XR's annotations into status ([#50](https://github.com/stuttgart-things/machinery-order-service/issues/50)) ([#56](https://github.com/stuttgart-things/machinery-order-service/issues/56)) ([78224c9](https://github.com/stuttgart-things/machinery-order-service/commit/78224c9bad3b60b077b03993052484eb7a38b398))

## [0.17.2](https://github.com/stuttgart-things/machinery-order-service/compare/v0.17.1...v0.17.2) (2026-11-30)


### Bug Fixes

* **dismiss:** XR counts as the order's by its order-id label (machinery v1.20.0) ([#55](https://github.com/stuttgart-things/machinery-order-service/issues/55)) ([02242a0](https://github.com/stuttgart-things/machinery-order-service/commit/02242a069794cd41755b4f24ec9eeb50421bcd5e)), closes [stuttgart-things/machinery#116](https://github.com/stuttgart-things/machinery/issues/116) [#49](https://github.com/stuttgart-things/machinery-order-service/issues/49)

## [0.17.1](https://github.com/stuttgart-things/machinery-order-service/compare/v0.17.0...v0.17.1) (2026-11-30)


### Bug Fixes

* **web:** show refusals of cancel and teardown in the detail page ([#52](https://github.com/stuttgart-things/machinery-order-service/issues/52)) ([#54](https://github.com/stuttgart-things/machinery-order-service/issues/54)) ([d38c0d9](https://github.com/stuttgart-things/machinery-order-service/commit/d38c0d9ad1d59037db341d10836d5cf12a230952)), closes [#49](https://github.com/stuttgart-things/machinery-order-service/issues/49)

# [0.17.0](https://github.com/stuttgart-things/machinery-order-service/compare/v0.16.0...v0.17.0) (2026-11-29)


### Features

* **api:** dismiss Failed/Cancelled orders without leftovers ([#49](https://github.com/stuttgart-things/machinery-order-service/issues/49)) ([#53](https://github.com/stuttgart-things/machinery-order-service/issues/53)) ([897358c](https://github.com/stuttgart-things/machinery-order-service/commit/897358c8e1c085a86f62224eda240ea76d0ca12a)), closes [#20](https://github.com/stuttgart-things/machinery-order-service/issues/20)

# [0.16.0](https://github.com/stuttgart-things/machinery-order-service/compare/v0.15.2...v0.16.0) (2026-11-29)


### Features

* **adopt:** adopted-by annotation, owner required when the file names none ([#48](https://github.com/stuttgart-things/machinery-order-service/issues/48)) ([9057465](https://github.com/stuttgart-things/machinery-order-service/commit/9057465e04e74325e7deb7e1164e95335aa79f2b))

## [0.15.2](https://github.com/stuttgart-things/machinery-order-service/compare/v0.15.1...v0.15.2) (2026-11-29)


### Bug Fixes

* **render:** claim-machinery-api trouble answers 502/503, not 400; one retry ([#44](https://github.com/stuttgart-things/machinery-order-service/issues/44)) ([#47](https://github.com/stuttgart-things/machinery-order-service/issues/47)) ([ab9077d](https://github.com/stuttgart-things/machinery-order-service/commit/ab9077d0aa504bab8846e8994095405a4cb65497))

## [0.15.1](https://github.com/stuttgart-things/machinery-order-service/compare/v0.15.0...v0.15.1) (2026-11-29)


### Bug Fixes

* **machinery:** follow cluster-scoped XRs whose file has a leftover namespace ([#45](https://github.com/stuttgart-things/machinery-order-service/issues/45)) ([#46](https://github.com/stuttgart-things/machinery-order-service/issues/46)) ([c289ebc](https://github.com/stuttgart-things/machinery-order-service/commit/c289ebced9402bf8fef9ceddf8f4afb3d076c624))

# [0.15.0](https://github.com/stuttgart-things/machinery-order-service/compare/v0.14.0...v0.15.0) (2026-11-28)


### Features

* adopt hand-written XRs (POST /api/v1/adopt, spec.adoptExclude) ([#43](https://github.com/stuttgart-things/machinery-order-service/issues/43)) ([bda5e33](https://github.com/stuttgart-things/machinery-order-service/commit/bda5e33789ab3da0cc6ee0015bf917f3090764fc))

# [0.14.0](https://github.com/stuttgart-things/machinery-order-service/compare/v0.13.0...v0.14.0) (2026-11-28)


### Features

* recover picks up open order and teardown pull requests (PROpen, TeardownPROpen) ([#42](https://github.com/stuttgart-things/machinery-order-service/issues/42)) ([df36e89](https://github.com/stuttgart-things/machinery-order-service/commit/df36e89ff30b6b7ebbc06dd569c3f3014b7cb193))

# [0.13.0](https://github.com/stuttgart-things/machinery-order-service/compare/v0.12.0...v0.13.0) (2026-11-28)


### Features

* recover lost Orders from git (POST /api/v1/recover, phase Recovered) ([#41](https://github.com/stuttgart-things/machinery-order-service/issues/41)) ([e4d98af](https://github.com/stuttgart-things/machinery-order-service/commit/e4d98affcaf92a4369033bc8205f39c33c8f7625)), closes [stuttgart-things/stuttgart-things#4823](https://github.com/stuttgart-things/stuttgart-things/issues/4823)

# [0.12.0](https://github.com/stuttgart-things/machinery-order-service/compare/v0.11.0...v0.12.0) (2026-11-27)


### Features

* ManagementCluster spec.allowedKinds limits the XR kinds a cluster takes orders for ([#39](https://github.com/stuttgart-things/machinery-order-service/issues/39)) ([#40](https://github.com/stuttgart-things/machinery-order-service/issues/40)) ([7fbdda5](https://github.com/stuttgart-things/machinery-order-service/commit/7fbdda5986e61fbd962d8665a5c68e26b318cbba)), closes [#25](https://github.com/stuttgart-things/machinery-order-service/issues/25)

# [0.11.0](https://github.com/stuttgart-things/machinery-order-service/compare/v0.10.0...v0.11.0) (2026-11-25)


### Features

* refuse an XR whose environmentConfig matches no EnvironmentConfig label ([#35](https://github.com/stuttgart-things/machinery-order-service/issues/35)) ([247e744](https://github.com/stuttgart-things/machinery-order-service/commit/247e7446cc39e4db98d44e6d1dbc69d3b4cd80b8)), closes [#32](https://github.com/stuttgart-things/machinery-order-service/issues/32)

# [0.10.0](https://github.com/stuttgart-things/machinery-order-service/compare/v0.9.0...v0.10.0) (2026-11-25)


### Features

* ManagementCluster capabilities, refuse orders for kinds the cluster does not offer ([#34](https://github.com/stuttgart-things/machinery-order-service/issues/34)) ([269311f](https://github.com/stuttgart-things/machinery-order-service/commit/269311fd18081746b450438ddbf2dadda52dd5dc))

# [0.9.0](https://github.com/stuttgart-things/machinery-order-service/compare/v0.8.0...v0.9.0) (2026-11-25)


### Features

* ManagementCluster health through machinery, not-ready clusters refuse orders ([#33](https://github.com/stuttgart-things/machinery-order-service/issues/33)) ([4c86899](https://github.com/stuttgart-things/machinery-order-service/commit/4c86899b47f6afbb7af47b8982ebfabec0ac8ea0))

# [0.8.0](https://github.com/stuttgart-things/machinery-order-service/compare/v0.7.0...v0.8.0) (2026-11-24)


### Features

* gRPC API for orders ([#24](https://github.com/stuttgart-things/machinery-order-service/issues/24)) ([0fd8bce](https://github.com/stuttgart-things/machinery-order-service/commit/0fd8bce5982337c785b516d88eadbb003a1af3d6))
* maximum lifetime for auto-merge orders ([#27](https://github.com/stuttgart-things/machinery-order-service/issues/27)) ([b58453e](https://github.com/stuttgart-things/machinery-order-service/commit/b58453e5cbda343e48a98e3712876aec39a02f9b))

# [0.7.0](https://github.com/stuttgart-things/machinery-order-service/compare/v0.6.0...v0.7.0) (2026-11-23)


### Features

* per-cluster claim-machinery-api and parameter prefixes in auto-merge rules ([#26](https://github.com/stuttgart-things/machinery-order-service/issues/26)) ([9533967](https://github.com/stuttgart-things/machinery-order-service/commit/953396707e22204103df3039dd23cc14d75a3e56)), closes [stuttgart-things/stuttgart-things#4828](https://github.com/stuttgart-things/stuttgart-things/issues/4828)

# [0.6.0](https://github.com/stuttgart-things/machinery-order-service/compare/v0.5.0...v0.6.0) (2026-11-22)


### Features

* **ui:** all orders view, filtered and grouped by group ([5c4b8ce](https://github.com/stuttgart-things/machinery-order-service/commit/5c4b8ce0331472e7a7ac2022f408d2df0c4485bf))

# [0.5.0](https://github.com/stuttgart-things/machinery-order-service/compare/v0.4.1...v0.5.0) (2026-11-22)


### Features

* teardown as a delete-claim pull request, delete order branches after merge ([ae0de36](https://github.com/stuttgart-things/machinery-order-service/commit/ae0de361f773ba6515cc477925783d022a389244)), closes [#19](https://github.com/stuttgart-things/machinery-order-service/issues/19) [#20](https://github.com/stuttgart-things/machinery-order-service/issues/20) [#19](https://github.com/stuttgart-things/machinery-order-service/issues/19) [#20](https://github.com/stuttgart-things/machinery-order-service/issues/20)

## [0.4.1](https://github.com/stuttgart-things/machinery-order-service/compare/v0.4.0...v0.4.1) (2026-11-19)


### Bug Fixes

* **controller:** auto-merge state in status.message ([20f0aa3](https://github.com/stuttgart-things/machinery-order-service/commit/20f0aa357ef22288f14748e603771c854e7c2e99))

# [0.4.0](https://github.com/stuttgart-things/machinery-order-service/compare/v0.3.0...v0.4.0) (2026-11-19)


### Features

* auto-merge when the order asks for it and a rule allows it ([40976db](https://github.com/stuttgart-things/machinery-order-service/commit/40976db3854e1751aaeac6824ea983c1630dc549))

# [0.3.0](https://github.com/stuttgart-things/machinery-order-service/compare/v0.2.0...v0.3.0) (2026-11-19)


### Features

* **api:** order visibility, management clusters, accepted status ([673eab8](https://github.com/stuttgart-things/machinery-order-service/commit/673eab8d3d9bde0dea424adf2c5995d99d4758b8)), closes [#12](https://github.com/stuttgart-things/machinery-order-service/issues/12) [#13](https://github.com/stuttgart-things/machinery-order-service/issues/13) [#14](https://github.com/stuttgart-things/machinery-order-service/issues/14) [#12](https://github.com/stuttgart-things/machinery-order-service/issues/12) [#13](https://github.com/stuttgart-things/machinery-order-service/issues/13) [#14](https://github.com/stuttgart-things/machinery-order-service/issues/14)

# [0.2.0](https://github.com/stuttgart-things/machinery-order-service/compare/v0.1.3...v0.2.0) (2026-11-16)


### Features

* **web:** orders fragment for the sthings-portal overview ([307bddf](https://github.com/stuttgart-things/machinery-order-service/commit/307bddfc02e0dc861abad81f59b544e316d4e32c))

## [0.1.3](https://github.com/stuttgart-things/machinery-order-service/compare/v0.1.2...v0.1.3) (2026-11-16)


### Bug Fixes

* pass the orderer to the render as requested_by ([f4b1cac](https://github.com/stuttgart-things/machinery-order-service/commit/f4b1cacbacd17e4a20674e8bce0616fe2f198ac7)), closes [#5](https://github.com/stuttgart-things/machinery-order-service/issues/5)
* split machinery's connection details into address and info ([0546bec](https://github.com/stuttgart-things/machinery-order-service/commit/0546bec884fa4eabbe90a8b187eba802a0448ba9)), closes [#6](https://github.com/stuttgart-things/machinery-order-service/issues/6)

## [0.1.2](https://github.com/stuttgart-things/machinery-order-service/compare/v0.1.1...v0.1.2) (2026-11-16)


### Bug Fixes

* **controller:** phase Deleted when a Ready XR is gone, keep the last live status ([0eb7459](https://github.com/stuttgart-things/machinery-order-service/commit/0eb74594b0bb1b3eed7b14b8929af9dc9d5f2ac8)), closes [stuttgart-things/stuttgart-things#4297](https://github.com/stuttgart-things/stuttgart-things/issues/4297) [stuttgart-things/stuttgart-things#4557](https://github.com/stuttgart-things/stuttgart-things/issues/4557)

## [0.1.1](https://github.com/stuttgart-things/machinery-order-service/compare/v0.1.0...v0.1.1) (2026-11-15)


### Bug Fixes

* **controller:** default flux.revisionField to the watch config's label Revision ([4a63ba9](https://github.com/stuttgart-things/machinery-order-service/commit/4a63ba98d2cbf03fd961d172bc56c5e8354cb298))
* **dagger:** build-image with the go.mod toolchain and the ko ldflag variables ([9fc0f95](https://github.com/stuttgart-things/machinery-order-service/commit/9fc0f95145ea1d7218dacf62cd844b026bea92fc))
* **deps:** golang.org/x/net v0.62.0 (CVE-2026-78661) ([b769cea](https://github.com/stuttgart-things/machinery-order-service/commit/b769cea6c36e1dd5218e82621e3386fc12780cd0))
* **release:** render the kustomize base from a neutral profile ([e13db2c](https://github.com/stuttgart-things/machinery-order-service/commit/e13db2ca974993a113103b8b70bd332286c1c4c8))

# [0.1.0](https://github.com/stuttgart-things/machinery-order-service/compare/v0.0.0...v0.1.0) (2026-11-14)


### Bug Fixes

* **dagger:** rename envtestK8sVersion, Dagger looked it up as envtestK8SVersion ([5d74b25](https://github.com/stuttgart-things/machinery-order-service/commit/5d74b252534ce9c6b16077031d216e3909da8b9d))


### Features

* deployment (KCL), Dagger module, image and release workflows ([9732535](https://github.com/stuttgart-things/machinery-order-service/commit/973253595e166641de28da18d5cd71bf38a9a1f5))
* skeleton - Order/ManagementCluster CRDs, controller, git delivery, REST/SSE API, UI stage 1 ([2256139](https://github.com/stuttgart-things/machinery-order-service/commit/2256139747643fbe8ee39c1dc3612405327bb2fc)), closes [stuttgart-things/stuttgart-things#4297](https://github.com/stuttgart-things/stuttgart-things/issues/4297) [#4300](https://github.com/stuttgart-things/machinery-order-service/issues/4300)
