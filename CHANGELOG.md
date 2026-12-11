# Changelog

## [1.12.10](https://github.com/tibrezus/harmostes/compare/v1.12.9...v1.12.10) (2026-12-11)


### Bug Fixes

* **release:** a failed npm publish must show npm's own reason ([#1054](https://github.com/tibrezus/harmostes/issues/1054)) ([6037eb0](https://github.com/tibrezus/harmostes/commit/6037eb0f454d745027a6e0811fda07b280129eaa)), closes [#1019](https://github.com/tibrezus/harmostes/issues/1019)

## [1.12.9](https://github.com/tibrezus/harmostes/compare/v1.12.8...v1.12.9) (2026-12-10)


### Bug Fixes

* **release:** npm provenance rides the OIDC identity — never a fixed flag ([#1044](https://github.com/tibrezus/harmostes/issues/1044)) ([691e7aa](https://github.com/tibrezus/harmostes/commit/691e7aaa4930903fa8c04648bf4363599b934f8f)), closes [#1019](https://github.com/tibrezus/harmostes/issues/1019)

## [1.12.8](https://github.com/tibrezus/harmostes/compare/v1.12.7...v1.12.8) (2026-12-10)


### Features

* **ui:** the wall splits lockstep DIRECTION — an alarm and a transient are not the same fact ([#98](https://github.com/tibrezus/harmostes/issues/98) phase 3) ([#1042](https://github.com/tibrezus/harmostes/issues/1042)) ([52583fa](https://github.com/tibrezus/harmostes/commit/52583fae26c8eaf24aa43720729530316e98fed4))

## [1.12.7](https://github.com/tibrezus/harmostes/compare/v1.12.6...v1.12.7) (2026-12-09)


### Features

* **ui:** the wall renders each fork's sync health — lag, drift, lockstep ([#98](https://github.com/tibrezus/harmostes/issues/98) phase 3) ([#1040](https://github.com/tibrezus/harmostes/issues/1040)) ([4d61dad](https://github.com/tibrezus/harmostes/commit/4d61dad558284742e1f7187064ce1cc01a92525b))

## [1.12.6](https://github.com/tibrezus/harmostes/compare/v1.12.5...v1.12.6) (2026-12-09)


### Bug Fixes

* **graph:** plugin event data rides the envelope payload into the Attempt ([#1034](https://github.com/tibrezus/harmostes/issues/1034)) ([3bee65a](https://github.com/tibrezus/harmostes/commit/3bee65ad9d050b483d814bf397d29ebe91037a01))

## [1.12.5](https://github.com/tibrezus/harmostes/compare/v1.12.4...v1.12.5) (2026-12-09)


### Bug Fixes

* **release:** npm trusted publishing is the default; NPM_TOKEN is the fallback ([#1019](https://github.com/tibrezus/harmostes/issues/1019)) ([#1028](https://github.com/tibrezus/harmostes/issues/1028)) ([9e8cdbf](https://github.com/tibrezus/harmostes/commit/9e8cdbf21ea0ad4bd1ef41ad7de920787850002a))

## [1.12.4](https://github.com/tibrezus/harmostes/compare/v1.12.3...v1.12.4) (2026-12-09)


### Bug Fixes

* **skills:** bump pinned skills rev to 6a1e89359155dea3fc213f2834fab06873cae1ce (values.yaml + .agents gitlink, kept coherent) ([#1026](https://github.com/tibrezus/harmostes/issues/1026)) ([cd04ac5](https://github.com/tibrezus/harmostes/commit/cd04ac5435504477335bfc7a1338b51ec2aba760))

## [1.12.3](https://github.com/tibrezus/harmostes/compare/v1.12.2...v1.12.3) (2026-12-09)


### Bug Fixes

* **ci:** decouple the golden fixture from the production skills pin — every skills bump was a 3-artefact change the bot never made ([#1027](https://github.com/tibrezus/harmostes/issues/1027)) ([#1029](https://github.com/tibrezus/harmostes/issues/1029)) ([83711c3](https://github.com/tibrezus/harmostes/commit/83711c3b7173b34668e557a0eeee9a0c99bed4e7))

## [1.12.2](https://github.com/tibrezus/harmostes/compare/v1.12.1...v1.12.2) (2026-12-09)


### Bug Fixes

* **ci:** authenticate skills-freshness's git push — the bump bot has failed every day since 2026-11-08 ([#1024](https://github.com/tibrezus/harmostes/issues/1024)) ([e11c61c](https://github.com/tibrezus/harmostes/commit/e11c61c0d7b8b0ef35130c65beecdd624026c838)), closes [#1023](https://github.com/tibrezus/harmostes/issues/1023)

## [1.12.1](https://github.com/tibrezus/harmostes/compare/v1.12.0...v1.12.1) (2026-12-09)


### Features

* **release:** npm rail for the MCP surface — platform packages, shim, registry listing ([#1021](https://github.com/tibrezus/harmostes/issues/1021)) ([33c3b76](https://github.com/tibrezus/harmostes/commit/33c3b76d962969a07695a7e254c0683c5bb77649))

## [1.12.0](https://github.com/tibrezus/harmostes/compare/v1.11.29...v1.12.0) (2026-12-08)


### Features

* **surface:** NotSurfaced mechanism and the docs drift gate ([#1014](https://github.com/tibrezus/harmostes/issues/1014)) ([b340c7f](https://github.com/tibrezus/harmostes/commit/b340c7f7d03f240c8df45fc6ee54a79da44ab9ee))

## [1.11.29](https://github.com/tibrezus/harmostes/compare/v1.11.28...v1.11.29) (2026-12-08)


### Bug Fixes

* **sol-pi:** initialize the pi theme in the test harness ([#1007](https://github.com/tibrezus/harmostes/issues/1007)) ([8772a5e](https://github.com/tibrezus/harmostes/commit/8772a5e345928a0a262b73e6df9af0c500b6b61f))

## [1.11.28](https://github.com/tibrezus/harmostes/compare/v1.11.27...v1.11.28) (2026-12-08)


### Bug Fixes

* **attempt:** derive the objective subject from the scope-config seam on a resolved CR ([#1005](https://github.com/tibrezus/harmostes/issues/1005)) ([#1006](https://github.com/tibrezus/harmostes/issues/1006)) ([00c85ad](https://github.com/tibrezus/harmostes/commit/00c85add534ec2b56f05ec8282436b9393e0f56a))

## [1.11.27](https://github.com/tibrezus/harmostes/compare/v1.11.26...v1.11.27) (2026-12-06)


### Features

* **surface:** CLI and MCP generate from the surface registry ([#996](https://github.com/tibrezus/harmostes/issues/996)) ([#1002](https://github.com/tibrezus/harmostes/issues/1002)) ([dc172f8](https://github.com/tibrezus/harmostes/commit/dc172f806f1ab703118a8a79651322b7a0b843ad))

## [1.11.26](https://github.com/tibrezus/harmostes/compare/v1.11.25...v1.11.26) (2026-12-06)


### Bug Fixes

* **release:** split archives per audience — OSS multiple-binaries error ([#999](https://github.com/tibrezus/harmostes/issues/999)) ([ef3d89c](https://github.com/tibrezus/harmostes/commit/ef3d89c871beb08fbb564b786932daf1b1fc9fa2))

## [1.11.25](https://github.com/tibrezus/harmostes/compare/v1.11.24...v1.11.25) (2026-12-06)


### Features

* harmostes suite — ops core, CLI, MCP over one implementation ([#996](https://github.com/tibrezus/harmostes/issues/996)) ([#997](https://github.com/tibrezus/harmostes/issues/997)) ([5ee42fe](https://github.com/tibrezus/harmostes/commit/5ee42fef9d59b3a6ce56c8d86fbbe661f6be1292))

## [1.11.24](https://github.com/tibrezus/harmostes/compare/v1.11.23...v1.11.24) (2026-12-02)


### Bug Fixes

* **ci:** the namespace probe pins the keep annotation, not just membership (Refs [#975](https://github.com/tibrezus/harmostes/issues/975)) ([#989](https://github.com/tibrezus/harmostes/issues/989)) ([1b3a5e1](https://github.com/tibrezus/harmostes/commit/1b3a5e1c11bd513ea188dea9f1d2e6965cdcb71b))

## [1.11.23](https://github.com/tibrezus/harmostes/compare/v1.11.22...v1.11.23) (2026-12-01)


### Bug Fixes

* **chart:** Namespace carries helm.sh/resource-policy keep — the annotation is the teardown invariant (Refs [#975](https://github.com/tibrezus/harmostes/issues/975), [#969](https://github.com/tibrezus/harmostes/issues/969)) ([#984](https://github.com/tibrezus/harmostes/issues/984)) ([e9f1c94](https://github.com/tibrezus/harmostes/commit/e9f1c947b4304c64e0bd459028bcefadf0f3ae88))

## [1.11.22](https://github.com/tibrezus/harmostes/compare/v1.11.21...v1.11.22) (2026-12-01)


### Bug Fixes

* **chart:** gate the Namespace object — externally-owned namespaces must not be in the release manifest ([#978](https://github.com/tibrezus/harmostes/issues/978)) ([f62cd94](https://github.com/tibrezus/harmostes/commit/f62cd94e5b906d2b3ebb6184771351610d93b825))

## [1.11.21](https://github.com/tibrezus/harmostes/compare/v1.11.20...v1.11.21) (2026-11-29)


### Bug Fixes

* **chart:** the controller's dapr sidecar is unconditional — the silent sidecar-less controller is dead ([#965](https://github.com/tibrezus/harmostes/issues/965)) ([#966](https://github.com/tibrezus/harmostes/issues/966)) ([89257f2](https://github.com/tibrezus/harmostes/commit/89257f21f2c4812c8c567aeb82333300a4165390))

## [1.11.20](https://github.com/tibrezus/harmostes/compare/v1.11.19...v1.11.20) (2026-11-21)


### Bug Fixes

* **observability:** the sidecar's plain-gRPC flag follows the observability decision, not the image pin ([#949](https://github.com/tibrezus/harmostes/issues/949)) ([#951](https://github.com/tibrezus/harmostes/issues/951)) ([f5f9f9c](https://github.com/tibrezus/harmostes/commit/f5f9f9c387729cdb0af2e2ec3c906c3ab722b627))

## [1.11.19](https://github.com/tibrezus/harmostes/compare/v1.11.18...v1.11.19) (2026-11-21)


### Bug Fixes

* **observability:** Attempt Jobs carry the OTLP endpoint, so the run half of the trace exports ([#943](https://github.com/tibrezus/harmostes/issues/943)) ([#944](https://github.com/tibrezus/harmostes/issues/944)) ([ba4eeb2](https://github.com/tibrezus/harmostes/commit/ba4eeb2873e079363027eaa9c57c94e2b63ec6d5))

## [1.11.18](https://github.com/tibrezus/harmostes/compare/v1.11.17...v1.11.18) (2026-11-20)


### Features

* **observability:** the consumer emits a dispatch span, so a wake's trace has its middle ([#928](https://github.com/tibrezus/harmostes/issues/928)) ([#931](https://github.com/tibrezus/harmostes/issues/931)) ([1df286c](https://github.com/tibrezus/harmostes/commit/1df286c630632530a09d11c2abb22e1ba71c9bc1))

## [1.11.17](https://github.com/tibrezus/harmostes/compare/v1.11.16...v1.11.17) (2026-11-18)


### Bug Fixes

* **attempt:** the reap asks the LATEST run, not the whole ledger ([#907](https://github.com/tibrezus/harmostes/issues/907)) ([#917](https://github.com/tibrezus/harmostes/issues/917)) ([e974bed](https://github.com/tibrezus/harmostes/commit/e974bed2b365c622d2a7a128d8d03235fb713c88))

## [1.11.16](https://github.com/tibrezus/harmostes/compare/v1.11.15...v1.11.16) (2026-11-18)


### Bug Fixes

* **attempt:** deterministic-class attempts terminalize on a green run ([#907](https://github.com/tibrezus/harmostes/issues/907)) ([#915](https://github.com/tibrezus/harmostes/issues/915)) ([c6ca92c](https://github.com/tibrezus/harmostes/commit/c6ca92ca3002134d499b6ef26021f24093fef57c))

## [1.11.15](https://github.com/tibrezus/harmostes/compare/v1.11.14...v1.11.15) (2026-11-18)


### Bug Fixes

* **attempt:** claimless success finalizes the non-review attempt; the reaper skips finished ledgers ([#907](https://github.com/tibrezus/harmostes/issues/907)) ([#912](https://github.com/tibrezus/harmostes/issues/912)) ([9b7f9f7](https://github.com/tibrezus/harmostes/commit/9b7f9f7c6c32286e5ad474795e475d3410a84f31))

## [1.11.14](https://github.com/tibrezus/harmostes/compare/v1.11.13...v1.11.14) (2026-11-15)


### Bug Fixes

* **agent:** name a mid-turn pi death — exit status + stderr tail, never a bare broken pipe ([#882](https://github.com/tibrezus/harmostes/issues/882)) ([#898](https://github.com/tibrezus/harmostes/issues/898)) ([8dd37bc](https://github.com/tibrezus/harmostes/commit/8dd37bcac7e573055d9343cee60ba275dd58609b))

## [1.11.13](https://github.com/tibrezus/harmostes/compare/v1.11.12...v1.11.13) (2026-11-14)


### Features

* **extensions:** the failover deadline — a busy local primary shifts to the cloud fallback via timeout ([#896](https://github.com/tibrezus/harmostes/issues/896)) ([d653cfb](https://github.com/tibrezus/harmostes/commit/d653cfb7267963d875809a9e81b6891a7cd1a427))

## [1.11.12](https://github.com/tibrezus/harmostes/compare/v1.11.11...v1.11.12) (2026-11-14)


### Bug Fixes

* **#707:** the fleet uid must not require a sessions claim ([#894](https://github.com/tibrezus/harmostes/issues/894)) ([c3f592b](https://github.com/tibrezus/harmostes/commit/c3f592b0558e7e19d19fc68f5144c46049e02884)), closes [#707](https://github.com/tibrezus/harmostes/issues/707)

## [1.11.11](https://github.com/tibrezus/harmostes/compare/v1.11.10...v1.11.11) (2026-11-14)


### Bug Fixes

* **#707:** runAsNonRoot belongs to the run container; the ownership init mounts the workflow leaf ([#892](https://github.com/tibrezus/harmostes/issues/892)) ([49b679a](https://github.com/tibrezus/harmostes/commit/49b679aafc7af57ddd88a1f43b11da96b9c38f2d)), closes [#707](https://github.com/tibrezus/harmostes/issues/707)

## [1.11.10](https://github.com/tibrezus/harmostes/compare/v1.11.9...v1.11.10) (2026-11-13)


### Bug Fixes

* **gate:** name the binding capacity dimension — the fleet session cap, not per-workflow claims ([#889](https://github.com/tibrezus/harmostes/issues/889)) ([075ffe8](https://github.com/tibrezus/harmostes/commit/075ffe88b5d69b640ca1ee11a94f7dbcb82e159c))
* **ui:** the fixture clock anchors to process start, not the hour ([#891](https://github.com/tibrezus/harmostes/issues/891)) ([49ebbb0](https://github.com/tibrezus/harmostes/commit/49ebbb09c78981905b4bcdbb8496063e93db3483))

## [1.11.9](https://github.com/tibrezus/harmostes/compare/v1.11.8...v1.11.9) (2026-11-13)


### Features

* **capacity:** the fleet-wide agent-session cap — two concurrent sessions, namespace-wide ([#887](https://github.com/tibrezus/harmostes/issues/887)) ([88de528](https://github.com/tibrezus/harmostes/commit/88de52829b9f99042864b093567debdf8243bad4))

## [1.11.8](https://github.com/tibrezus/harmostes/compare/v1.11.7...v1.11.8) (2026-11-12)


### Bug Fixes

* **#707:** uid separation for worker pods — inert by default, with a boot ownership migration ([#884](https://github.com/tibrezus/harmostes/issues/884)) ([50560de](https://github.com/tibrezus/harmostes/commit/50560de327298d098f6e1121695fe236b188bfc4))

## [1.11.7](https://github.com/tibrezus/harmostes/compare/v1.11.6...v1.11.7) (2026-11-10)


### Features

* the fleet chain nets strata/anthropic/q2_0 → qwen3.8-flash → glm-5.3-flash ([#880](https://github.com/tibrezus/harmostes/issues/880)) ([0c9b705](https://github.com/tibrezus/harmostes/commit/0c9b7054f27a57dec62afa5cc87b08266283253c))

## [1.11.6](https://github.com/tibrezus/harmostes/compare/v1.11.5...v1.11.6) (2026-11-09)


### Bug Fixes

* **attempt:** reaper respects run evidence — green weeklies never reap ([#874](https://github.com/tibrezus/harmostes/issues/874)) ([#877](https://github.com/tibrezus/harmostes/issues/877)) ([723df69](https://github.com/tibrezus/harmostes/commit/723df69a3af64c4374f002b06591d84e207e20fd))

## [1.11.5](https://github.com/tibrezus/harmostes/compare/v1.11.4...v1.11.5) (2026-11-04)


### Bug Fixes

* **release:** gate BEHIND rescue — gh --jq takes one argument ([#862](https://github.com/tibrezus/harmostes/issues/862)) ([8343400](https://github.com/tibrezus/harmostes/commit/834340087d9aa5a50d7141c1d7fc600c1c8562fc)), closes [#861](https://github.com/tibrezus/harmostes/issues/861)

## [1.11.4](https://github.com/tibrezus/harmostes/compare/v1.11.3...v1.11.4) (2026-11-04)


### Bug Fixes

* **skills:** bump pinned skills rev to 0b3ebc5 (coding-style v3) ([#859](https://github.com/tibrezus/harmostes/issues/859)) ([bcc285b](https://github.com/tibrezus/harmostes/commit/bcc285bffe7a373cb0303074a7f6837d46576f34)), closes [#858](https://github.com/tibrezus/harmostes/issues/858)

## [1.11.3](https://github.com/tibrezus/harmostes/compare/v1.11.2...v1.11.3) (2026-11-04)


### Bug Fixes

* **skills:** bump pinned skills rev to 84a63ea (coding-style lands) ([#855](https://github.com/tibrezus/harmostes/issues/855)) ([778ecb8](https://github.com/tibrezus/harmostes/commit/778ecb8bcfc245654ac46617a1db4ed5e6c77bfd)), closes [#854](https://github.com/tibrezus/harmostes/issues/854)

## [1.11.2](https://github.com/tibrezus/harmostes/compare/v1.11.1...v1.11.2) (2026-11-04)


### Features

* **resolver:** the fork-conflict-resolver localizes to its template repo — the chart stops carrying it ([#851](https://github.com/tibrezus/harmostes/issues/851)) ([485d4ed](https://github.com/tibrezus/harmostes/commit/485d4ed32a5d6373d0e35fbfbbab8f8e71ad4105))

## [1.11.1](https://github.com/tibrezus/harmostes/compare/v1.11.0...v1.11.1) (2026-11-01)


### Features

* **release:** patch-only automatic cuts — minors become milestone-driven (Release-As) ([#842](https://github.com/tibrezus/harmostes/issues/842)) ([efad9c7](https://github.com/tibrezus/harmostes/commit/efad9c7450aa00c74ef051197db77136671dbddd))

## [1.11.0](https://github.com/tibrezus/harmostes/compare/v1.10.0...v1.11.0) (2026-11-01)


### Features

* **fork-sync:** group defs — trust an aggregate PluginResult when the sync emits one ([#839](https://github.com/tibrezus/harmostes/issues/839)) ([41553d1](https://github.com/tibrezus/harmostes/commit/41553d14d8d8cf44a15d24d233d5a0ed0f87a576))

## [1.10.0](https://github.com/tibrezus/harmostes/compare/v1.9.5...v1.10.0) (2026-11-01)


### Features

* **tools:** the CR conformance tool moves into the kernel ([#832](https://github.com/tibrezus/harmostes/issues/832)) ([82e7372](https://github.com/tibrezus/harmostes/commit/82e7372b9cc25938e84bba90c5e53c01dc03580a))

## [1.9.5](https://github.com/tibrezus/harmostes/compare/v1.9.4...v1.9.5) (2026-10-31)


### Bug Fixes

* **skills:** bump the served-revision pin to live agents main ([#827](https://github.com/tibrezus/harmostes/issues/827)) ([bfe65fb](https://github.com/tibrezus/harmostes/commit/bfe65fbc64d0eeb6c98658530807553640d46756))

## [1.9.4](https://github.com/tibrezus/harmostes/compare/v1.9.3...v1.9.4) (2026-10-29)


### Bug Fixes

* **chart:** phase 4 decommission — the engine and every template leave the chart ([#823](https://github.com/tibrezus/harmostes/issues/823)) ([541b2ea](https://github.com/tibrezus/harmostes/commit/541b2ea3378d8ec04c8d625e73a647301e347c52))

## [1.9.3](https://github.com/tibrezus/harmostes/compare/v1.9.2...v1.9.3) (2026-10-29)


### Bug Fixes

* **chart:** forkMaintenance.payload chart|external — the engine payload writer moves out (three-tier 3a, [#789](https://github.com/tibrezus/harmostes/issues/789)) ([#817](https://github.com/tibrezus/harmostes/issues/817)) ([17215dc](https://github.com/tibrezus/harmostes/commit/17215dcc628c16bf218b28804339a83a5c924885))

## [1.9.2](https://github.com/tibrezus/harmostes/compare/v1.9.1...v1.9.2) (2026-10-28)


### Bug Fixes

* **fleet:** the thinking-wire extension crashed at load — the factory parameter rename missed the call site ([#814](https://github.com/tibrezus/harmostes/issues/814)) ([60f4801](https://github.com/tibrezus/harmostes/commit/60f4801932a434f3d721d0d4ec72006aca031952))

## [1.9.1](https://github.com/tibrezus/harmostes/compare/v1.9.0...v1.9.1) (2026-10-28)


### Bug Fixes

* **ui:** comment re-attachment applies once (1c live-verification follow-up) ([#810](https://github.com/tibrezus/harmostes/issues/810)) ([b176e44](https://github.com/tibrezus/harmostes/commit/b176e441434928dded0f4967fda91944ec1f7e0f))

## [1.9.0](https://github.com/tibrezus/harmostes/compare/v1.8.0...v1.9.0) (2026-10-28)


### Features

* **fleet:** the template's thinking knob becomes real on the wire — anthropic-object thinking for the mtplx-class engines ([#811](https://github.com/tibrezus/harmostes/issues/811)) ([60e4ba0](https://github.com/tibrezus/harmostes/commit/60e4ba09be6bbb9c2bd25b5ce92943a02ae5b6e0))

## [1.8.0](https://github.com/tibrezus/harmostes/compare/v1.7.1...v1.8.0) (2026-10-28)


### Features

* **three-tier 1c:** the Template CR becomes self-describing; the write path retargets ([#808](https://github.com/tibrezus/harmostes/issues/808)) ([727261a](https://github.com/tibrezus/harmostes/commit/727261aeed99465d6442758d658a8d5685e0940c))

## [1.7.1](https://github.com/tibrezus/harmostes/compare/v1.7.0...v1.7.1) (2026-10-28)


### Bug Fixes

* **worker:** the usage string knows init-runtime ([#786](https://github.com/tibrezus/harmostes/issues/786) follow-up) — the subcommand shipped but both help strings still said run|consumer ([#806](https://github.com/tibrezus/harmostes/issues/806)) ([0afa324](https://github.com/tibrezus/harmostes/commit/0afa324662490f24c2de0acbd0a0076da24fe89c))

## [1.7.0](https://github.com/tibrezus/harmostes/compare/v1.6.0...v1.7.0) (2026-10-28)


### Features

* **#2833:** the lineage carries the trace, not the transcript (ADR-0022) ([#805](https://github.com/tibrezus/harmostes/issues/805)) ([7a0c12b](https://github.com/tibrezus/harmostes/commit/7a0c12b4781baa3ff684512bcacc61b5d5ca591f))
* **release:** the release gate — patch-only automation, owner-gated minors ([#800](https://github.com/tibrezus/harmostes/issues/800)) ([10a8fbc](https://github.com/tibrezus/harmostes/commit/10a8fbc950cc90526f945cf7c4c2c5378c917db3))


### Bug Fixes

* **release:** gate provenance marker matches the bot's actual footer ([#803](https://github.com/tibrezus/harmostes/issues/803)) ([de2986b](https://github.com/tibrezus/harmostes/commit/de2986b54ea85b539030993cb2caa18d04d6956b))
* **release:** gate skips creation-time label events and unreadable bodies ([#802](https://github.com/tibrezus/harmostes/issues/802)) ([fa46206](https://github.com/tibrezus/harmostes/commit/fa462069e70aa7c4c05b61b8d3d372311a64c4fd))

## [1.6.0](https://github.com/tibrezus/harmostes/compare/v1.5.1...v1.6.0) (2026-10-26)


### Features

* **runtime:** the materialization seam — universal⊕template-delta extensions, harness pin, aggregated plugin mount ([#786](https://github.com/tibrezus/harmostes/issues/786)) ([#798](https://github.com/tibrezus/harmostes/issues/798)) ([fd7fc7f](https://github.com/tibrezus/harmostes/commit/fd7fc7f99a2509a4d6b679e0da1dffa04a4f4022))

## [1.5.1](https://github.com/tibrezus/harmostes/compare/v1.5.0...v1.5.1) (2026-10-26)


### Bug Fixes

* **chart:** the controller's dapr requirement and its sidecar are ONE contract ([#795](https://github.com/tibrezus/harmostes/issues/795)) ([6518e19](https://github.com/tibrezus/harmostes/commit/6518e19a30579b871fb887f340116919cf67ced1))
* **rbac:** grant events.events.k8s.io — the post-deprecation recorder writes v1 Events ([#797](https://github.com/tibrezus/harmostes/issues/797)) ([4b902ff](https://github.com/tibrezus/harmostes/commit/4b902ff917d35c463c520a41fdd4899f51276a09))

## [1.5.0](https://github.com/tibrezus/harmostes/compare/v1.4.1...v1.5.0) (2026-10-26)


### Features

* **#785:** AgentProfile CRD — the deployment's agentic decision surface (phase 1a, inert) ([#794](https://github.com/tibrezus/harmostes/issues/794)) ([9f8e0a3](https://github.com/tibrezus/harmostes/commit/9f8e0a3ff5e0e901a7d077b4bde29c53f4a414b9))

## [1.4.1](https://github.com/tibrezus/harmostes/compare/v1.4.0...v1.4.1) (2026-10-26)


### Features

* **#781:** the generic agent model — one knob for every workflow + the wired fallback for the fleet's pinned primary ([#781](https://github.com/tibrezus/harmostes/pull/781))

## [1.4.0](https://github.com/tibrezus/harmostes/compare/v1.3.6...v1.4.0) (2026-10-25)


### Features

* **#778:** the kernel ships logic, not decisions — config contract enforced at the render ([#779](https://github.com/tibrezus/harmostes/issues/779)) ([633bde0](https://github.com/tibrezus/harmostes/commit/633bde0e13fb8bb91b1c69ecda533ef78c66e533))

## [1.3.6](https://github.com/tibrezus/harmostes/compare/v1.3.5...v1.3.6) (2026-10-25)


### Bug Fixes

* **#704:** the release Dockerfile ships the plugins — both images pinned ([#774](https://github.com/tibrezus/harmostes/pull/774))

## [1.3.5](https://github.com/tibrezus/harmostes/compare/v1.3.4...v1.3.5) (2026-10-25)


### Bug Fixes

* **#704:** builtin-plugin image parity — coverage_carry.py and research_digest.py now ship ([#772](https://github.com/tibrezus/harmostes/pull/772))

## [1.3.4](https://github.com/tibrezus/harmostes/compare/v1.3.3...v1.3.4) (2026-10-25)


### Features

* **#725:** the compound is served, not searched for — research-prior.md at assembly + the one-context pillar frame ([#770](https://github.com/tibrezus/harmostes/pull/770))

## [1.3.3](https://github.com/tibrezus/harmostes/compare/v1.3.2...v1.3.3) (2026-10-25)


### Features

* **#749:** verdict_post refuses a second verdict at a head whose trailer already stands — the #567 currency mirrored tool-side ([#768](https://github.com/tibrezus/harmostes/pull/768))

## [1.3.2](https://github.com/tibrezus/harmostes/compare/v1.3.1...v1.3.2) (2026-10-25)


### Features

* **PR-REVIEW-7:** the review starts only when CI is green ([#766](https://github.com/tibrezus/harmostes/pull/766))

## [1.3.1](https://github.com/tibrezus/harmostes/compare/v1.3.0...v1.3.1) (2026-10-24)


### Features

* **#749 Phase 3:** post-review.sh deleted — the sweep consumes, the tools converge ([#763](https://github.com/tibrezus/harmostes/pull/763))

## [1.3.0](https://github.com/tibrezus/harmostes/compare/v1.2.1...v1.3.0) (2026-10-24)


### Features

* **release:** Conventional Commits + release-please, tag-driven GoReleaser ([#757](https://github.com/tibrezus/harmostes/issues/757)) ([#758](https://github.com/tibrezus/harmostes/issues/758)) ([6cdf2f5](https://github.com/tibrezus/harmostes/commit/6cdf2f5e0cd1ae13b45bf4aa01649a1b5c747537))
