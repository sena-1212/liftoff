# PR 이력 / PR history

스크립트가 만드는 파일이에요. 손으로 고치지 않아요. 리뷰 에이전트는 이 파일을 읽지 않고, 위험 점수 계산이 위험 경로 칸을 읽어요.
Generated. The review agent does not read this file; the risk score reads the risky paths.

## 위험 경로 / Risky paths

장애나 revert가 있었던 경로는 그 날짜부터 정해진 기간 동안 HIGH로 봐요. / Paths with an incident or revert score HIGH for a set period after its date.

- `cmd/liftoff-server/main.go` · 🔴 94 · #2, #5, #8, #10, #14, #16, #32, #38, #40, #45, #51, #52, #60, #71, #72, #79, #28, #30, #43, #78, #4
- `cmd/liftoff-server/main_test.go` · 🔴 94 · #2, #5, #14, #16, #51, #71, #41, #43, #78, #4, #67
- `intent/cloud-deploy.md` · 🔴 94 · #2, #14, #71, #81
- `internal/api/api.go` · 🔴 94 · #2, #8, #9, #14, #32, #38, #40, #45, #51, #52, #60, #71, #72, #74, #79, #43, #46, #4
- `internal/api/api_test.go` · 🔴 94 · #2, #8, #9, #14, #45, #51, #54, #60, #71, #41, #46, #78
- `internal/api/apps_test.go` · 🔴 94 · #2, #51, #60, #71, #68
- `internal/api/auth.go` · 🔴 94 · #2, #71
- `internal/api/auth_internal_test.go` · 🔴 94 · #2, #9, #71, #41
- `internal/api/bodylimit_test.go` · 🔴 94 · #2
- `internal/api/requestlimit_test.go` · 🔴 94 · #2, #51, #71
- `internal/api/requestlog_test.go` · 🔴 94 · #2, #51, #71, #41, #4
- `plan/cloud-deploy-1-api-auth.md` · 🔴 94 · #2, #71, #27
- `spec/cloud-deploy-1-api-auth.md` · 🔴 94 · #2, #71, #81, #27
- `test/e2e/auth_test.go` · 🔴 94 · #2, #71, #78
- `test/e2e/system_test.go` · 🔴 94 · #2, #5, #8, #10, #14, #32, #38, #40, #44, #51, #60, #71, #43, #46, #78, #69
- `units/cloud-deploy.md` · 🔴 94 · #2, #14, #16, #71, #81, #23, #26, #4
- `README.md` · 🔴 94 · #5, #8, #27
- `cmd/liftoff-agent/main.go` · 🔴 94 · #5, #10, #16, #51, #52, #60, #76
- `cmd/liftoff-agent/main_test.go` · 🔴 94 · #5, #52
- `docs/operations.md` · 🔴 94 · #5, #8, #9, #10, #14, #16, #32, #38, #40, #51, #52, #54, #60, #71, #72, #79, #23, #33, #55, #57, #26, #13, #53, #27
- `go.mod` · 🔴 94 · #5, #7, #16, #32, #38, #44, #18
- `intent/app-isolation-limits.md` · 🔴 94 · #5
- `internal/agent/agent.go` · 🔴 94 · #5, #8, #9, #10, #16, #36, #51, #52, #60, #71, #72, #76, #79
- `internal/agent/agent_test.go` · 🔴 94 · #5, #8, #36, #51, #52, #60, #72, #76, #41, #43
- `internal/agent/client.go` · 🔴 94 · #5, #51, #52, #79
- `internal/agent/client_test.go` · 🔴 94 · #5, #52, #60, #67
- `internal/agent/limits_test.go` · 🔴 94 · #5, #36, #51, #67
- `internal/agent/protocol.go` · 🔴 94 · #5, #8, #9, #10, #36
- `internal/api/actions.go` · 🔴 94 · #5, #8, #52, #54, #60, #72
- `internal/api/agent.go` · 🔴 94 · #5, #51, #52, #60
- `internal/api/limits_test.go` · 🔴 94 · #5, #71, #46, #31, #53
- `internal/deploy/deploy.go` · 🔴 94 · #5, #8, #9, #36, #40, #60, #72, #79
- `internal/dockerrt/builder.go` · 🔴 94 · #5, #8, #51, #72, #76, #79
- `internal/dockerrt/builder_test.go` · 🔴 94 · #5, #8, #51, #72, #76, #41, #64
- `internal/dockerrt/runtime.go` · 🔴 94 · #5, #9, #10, #16, #40, #51, #60, #71, #72
- `internal/dockerrt/runtime_test.go` · 🔴 94 · #5, #10, #16, #40, #51, #71, #46, #64
- `internal/dockerrt/tail.go` · 🔴 94 · #5
- `internal/dockerrt/tail_test.go` · 🔴 94 · #5, #51, #64
- `internal/queue/limits_test.go` · 🔴 94 · #5, #8, #16, #36, #45, #51, #41, #46, #53, #66
- `internal/queue/queue.go` · 🔴 94 · #5, #8, #9, #10, #14, #16, #36, #40, #45, #51, #52, #60, #71, #72, #79, #30, #41, #31, #53
- `internal/queue/queue_test.go` · 🔴 94 · #5, #8, #36, #45, #51, #54, #41, #66
- `internal/queue/requests.go` · 🔴 94 · #5, #8, #9, #36, #45, #54, #60, #71, #72, #30
- `internal/queue/requests_test.go` · 🔴 94 · #5, #8, #14, #36, #45, #54, #41, #43, #46, #78, #66
- `internal/queue/turn.go` · 🔴 94 · #5, #9, #10, #16, #36, #40, #45, #52, #60, #71, #72, #29, #30
- `internal/queue/turn_test.go` · 🔴 94 · #5, #10, #36, #40, #45, #51, #52, #72, #41, #66
- `internal/remote/remote.go` · 🔴 94 · #5, #8, #9, #10, #36, #51, #52, #60, #72
- `internal/remote/runner.go` · 🔴 94 · #5, #8, #9, #10, #14, #16, #36, #40, #51, #52, #60, #72, #30, #46
- `internal/remote/runner_db_test.go` · 🔴 94 · #5, #8, #9, #10, #14, #16, #36, #45, #51, #52, #60, #72, #30, #41, #43, #46, #78, #31, #53, #67
- `internal/remote/runner_test.go` · 🔴 94 · #5, #36, #40, #45, #52, #46, #67
- `internal/store/migrations/0006_app_isolation_limits.sql` · 🔴 94 · #5
- `plan/app-isolation-limits.md` · 🔴 94 · #5, #71, #27
- `spec/app-isolation-limits.md` · 🔴 94 · #5
- `test/e2e/e2e_test.go` · 🔴 94 · #5, #9, #40, #44, #51, #43
- `test/e2e/isolation_test.go` · 🔴 94 · #5, #16, #44, #46, #78, #69
- `test/e2e/late_test.go` · 🔴 94 · #5, #16, #43, #46
- `test/e2e/proxycheck_test.go` · 🔴 94 · #5, #14, #51, #41, #43, #46, #78, #69
- `test/e2e/proxyfacts_test.go` · 🔴 94 · #5, #44, #41, #43, #78
- `test/e2e/proxyinstance_test.go` · 🔴 94 · #5, #36, #43, #78, #69
- `test/e2e/rollback_test.go` · 🔴 94 · #5, #44, #54, #41, #43, #46, #78, #69
- `test/e2e/testdata/sampleapp/main.go` · 🔴 94 · #5, #9, #40, #79, #43, #69
- `.agents/skills/post-deploy-watch/SKILL.md` · 🔴 94 · #6, #82
- `.agents/skills/post-deploy-watch/examples/post-deploy-watch.yml` · 🔴 94 · #6
- `.agents/skills/post-deploy-watch/examples/watch.json` · 🔴 94 · #6
- `.agents/skills/post-deploy-watch/scripts/watch.py` · 🔴 94 · #6
- `.agents/skills/pr-review-setup/SKILL.md` · 🔴 94 · #6, #7, #82, #11
- `.agents/skills/pr-review-setup/kit/hook_pre_pr.py` · 🔴 94 · #6
- `.agents/skills/pr-review-setup/kit/learn.py` · 🔴 94 · #6, #7, #82
- `.agents/skills/pr-review-setup/kit/pr-review.yml` · 🔴 94 · #6, #82
- `.agents/skills/pr-review-setup/kit/pull_request_template.md` · 🔴 94 · #6
- `.agents/skills/pr-review-setup/kit/review.py` · 🔴 94 · #6, #7, #82
- `.agents/skills/pr-review-setup/setup.py` · 🔴 94 · #6, #7, #82
- `.agents/skills/pr-review/SKILL.md` · 🔴 94 · #6, #82
- `.agents/skills/pr-review/examples/review.json` · 🔴 94 · #6
- `.agents/skills/pr-review/kit/review.py` · 🔴 94 · #6, #7, #82
- `.agents/skills/review-md/SKILL.md` · 🔴 94 · #6, #7, #82
- `.agents/skills/review-md/examples/eval-case.json` · 🔴 94 · #6
- `.agents/skills/review-md/kit/learn.py` · 🔴 94 · #6, #7, #82
- `.agents/skills/review-md/kit/review.py` · 🔴 94 · #6, #7, #82
- `.claude/skills/post-deploy-watch` · 🔴 94 · #6
- `.claude/skills/pr-review` · 🔴 94 · #6
- `.claude/skills/pr-review-setup` · 🔴 94 · #6
- `.claude/skills/review-md` · 🔴 94 · #6
- `.github/pr-review/review.py` · 🔴 94 · #6, #7, #82
- `skills-lock.json` · 🔴 94 · #6, #7, #82, #11
- `.github/pr-review/config.json` · 🔴 94 · #7, #82, #23
- `.github/pr-review/learn.py` · 🔴 94 · #7, #82
- `Dockerfile` · 🔴 94 · #7, #40, #79, #17, #22
- `internal/deploy/deploy_test.go` · 🔴 94 · #8, #9, #36, #51, #41, #64
- `internal/deploy/fake.go` · 🔴 94 · #8, #9, #36
- `internal/gitref/sha.go` · 🔴 94 · #8
- `internal/queue/pending_test.go` · 🔴 94 · #8, #36, #45, #51, #66
- `internal/store/deployments.go` · 🔴 94 · #8, #40, #45, #54, #60, #71, #72, #79, #28
- `internal/store/migrations/0007_deploy_latest.sql` · 🔴 94 · #8
- `internal/webhook/webhook.go` · 🔴 94 · #8, #40
- `test/e2e/deploy_test.go` · 🔴 94 · #8, #51, #43, #78, #69
- `internal/agent/timeout_test.go` · 🔴 94 · #9, #36, #51, #67
- `internal/agent/timeouts_test.go` · 🔴 94 · #9, #36, #51, #41, #67
- `internal/api/apps.go` · 🔴 94 · #9, #10, #14, #60, #71
- `internal/api/timeouts_test.go` · 🔴 94 · #9, #51, #71, #41
- `internal/dockerrt/stop_test.go` · 🔴 94 · #9
- `internal/kamalproxy/kamalproxy.go` · 🔴 94 · #9, #36, #60, #72
- `internal/kamalproxy/kamalproxy_test.go` · 🔴 94 · #9, #36, #64
- `internal/queue/timeouts_test.go` · 🔴 94 · #9, #14, #36, #45, #71, #41, #66
- `internal/remote/timeouts_test.go` · 🔴 94 · #9, #36, #51, #41
- `internal/store/apps.go` · 🔴 94 · #9, #10, #40, #45, #51, #60, #71, #72, #74, #79
- `internal/store/migrations/0008_app_deploy_timeouts.sql` · 🔴 94 · #9
- `test/e2e/apptimeouts_test.go` · 🔴 94 · #9, #44, #51, #46, #69
- `internal/agent/container_test.go` · 🔴 94 · #10, #36, #51
- `internal/api/container_test.go` · 🔴 94 · #10, #45, #46
- `internal/queue/restart_test.go` · 🔴 94 · #10, #36, #45, #41, #43, #46, #66
- `internal/remote/container_db_test.go` · 🔴 94 · #10, #45, #51, #52, #41, #46, #67
- `internal/store/migrations/0009_container_state.sql` · 🔴 94 · #10
- `test/e2e/containercheck_test.go` · 🔴 94 · #10, #51, #69
- `.github/workflows/checks.yml` · 🔴 94 · #14, #32, #51, #33, #55, #12, #19, #39
- `docs/design.md` · 🔴 94 · #14, #16, #32, #38, #40, #60, #71, #72, #33, #26, #27
- `internal/deploy/host.go` · 🔴 94 · #14
- `internal/deploy/host_test.go` · 🔴 94 · #14
- `plan/cloud-deploy-3-app-vm.md` · 🔴 94 · #14, #71, #27
- `spec/cloud-deploy-3-app-vm.md` · 🔴 94 · #14, #71, #81
- `test/cloudverify/.dockerignore` · 🔴 94 · #14
- `test/cloudverify/Dockerfile` · 🔴 94 · #14
- `test/cloudverify/README.md` · 🔴 94 · #14, #16, #71
- `test/cloudverify/app.json` · 🔴 94 · #14
- `test/cloudverify/go.mod` · 🔴 94 · #14
- `test/cloudverify/main.go` · 🔴 94 · #14, #16
- `test/cloudverify/main_test.go` · 🔴 94 · #14, #16, #69
- `test/cloudverify/probe.json` · 🔴 94 · #14
- `go.sum` · 🔴 94 · #16, #32, #44, #18
- `internal/agent/pull_test.go` · 🔴 94 · #16, #51, #67
- `internal/awsbuild/awsbuild.go` · 🔴 94 · #16, #60, #79
- `internal/awsbuild/build.sh` · 🔴 94 · #16, #72, #76
- `internal/awsbuild/builder.go` · 🔴 94 · #16, #60, #72, #76, #79
- `internal/awsbuild/builder_test.go` · 🔴 94 · #16, #60, #72, #76, #64
- `internal/awsbuild/credentials_test.go` · 🔴 94 · #16
- `internal/awsbuild/ecr.go` · 🔴 94 · #16, #60
- `internal/awsbuild/ecr_test.go` · 🔴 94 · #16, #64
- `internal/awsbuild/script_test.go` · 🔴 94 · #16, #72, #76, #64
- `internal/dockerrt/pull.go` · 🔴 94 · #16, #51, #60, #71
- `internal/dockerrt/pull_test.go` · 🔴 94 · #16, #51, #60, #64
- `internal/queue/external_build_test.go` · 🔴 94 · #16, #45, #52, #66
- `internal/remote/external_build_db_test.go` · 🔴 94 · #16, #45, #51, #52, #54, #60, #41, #46, #67
- `internal/store/migrate_upgrade_test.go` · 🔴 94 · #16, #45, #52, #60, #72, #53
- `internal/store/migrations/0010_external_build.sql` · 🔴 94 · #16
- `plan/cloud-deploy-5-build-service.md` · 🔴 94 · #16, #27
- `spec/cloud-deploy-5-build-service.md` · 🔴 94 · #16, #81
- `test/cloudverify/buildcases/add-credentials.Dockerfile` · 🔴 94 · #16
- `test/cloudverify/buildcases/add-docker-api.Dockerfile` · 🔴 94 · #16
- `test/cloudverify/buildcases/failure.Dockerfile` · 🔴 94 · #16
- `test/cloudverify/buildcases/host-network.Dockerfile` · 🔴 94 · #16
- `test/cloudverify/buildcases/insecure.Dockerfile` · 🔴 94 · #16
- `test/cloudverify/buildcases/packages.Dockerfile` · 🔴 94 · #16
- `test/cloudverify/buildcases/syntax-frontend.Dockerfile` · 🔴 94 · #16
- `test/cloudverify/buildcases/timeout.Dockerfile` · 🔴 94 · #16
- `test/cloudverify/buildspec.yml` · 🔴 94 · #16
- `test/e2e/registry_test.go` · 🔴 94 · #16, #51, #69
- `.dockerignore` · 🔴 94 · #32
- `.github/dependabot.yml` · 🔴 94 · #32
- `.gitignore` · 🔴 94 · #32, #44
- `Makefile` · 🔴 94 · #32, #44, #51, #78
- `cmd/liftoff-server/deliveries.go` · 🔴 94 · #32, #28
- `cmd/liftoff-server/deliveries_test.go` · 🔴 94 · #32, #28
- `cmd/liftoff-server/login.go` · 🔴 94 · #32, #38, #40, #51, #72
- `cmd/liftoff-server/login_test.go` · 🔴 94 · #32, #38, #40, #51, #72, #67
- `cmd/liftoff-server/prune.go` · 🔴 94 · #32, #79
- `cmd/liftoff-server/prune_test.go` · 🔴 94 · #32
- `intent/user-onboarding.md` · 🔴 94 · #32, #71, #81
- `internal/api/login.go` · 🔴 94 · #32, #38, #46
- `internal/api/login_test.go` · 🔴 94 · #32, #38, #45, #51, #46, #68
- `internal/api/session.go` · 🔴 94 · #32, #38, #40, #60
- `internal/api/users.go` · 🔴 94 · #32, #40
- `internal/api/users_test.go` · 🔴 94 · #32, #45, #71, #46
- `internal/github/login.go` · 🔴 94 · #32, #38
- `internal/github/login_test.go` · 🔴 94 · #32, #38, #64
- `internal/store/machines.go` · 🔴 94 · #32
- `internal/store/migrations/0012_users_and_sessions.sql` · 🔴 94 · #32
- `internal/store/sessions.go` · 🔴 94 · #32, #45
- `internal/store/sessions_test.go` · 🔴 94 · #32, #45, #66
- `internal/store/users.go` · 🔴 94 · #32, #40, #45
- `internal/store/users_test.go` · 🔴 94 · #32
- `plan/user-onboarding-1-signup-approval.md` · 🔴 94 · #32, #71, #81
- `spec/user-onboarding-1-signup-approval.md` · 🔴 94 · #32, #71, #81
- `units/user-onboarding.md` · 🔴 94 · #32, #38, #40, #60, #71, #72, #81, #33, #39, #37
- `web/.node-version` · 🔴 94 · #32
- `web/.npmrc` · 🔴 94 · #32
- `web/biome.json` · 🔴 94 · #32
- `web/index.html` · 🔴 94 · #32, #37
- `web/package-lock.json` · 🔴 94 · #32, #79
- `web/package.json` · 🔴 94 · #32, #79
- `web/public/apple-touch-icon.png` · 🔴 94 · #32
- `web/public/favicon.ico` · 🔴 94 · #32
- `web/public/favicon.svg` · 🔴 94 · #32
- `web/public/theme.js` · 🔴 94 · #32
- `web/src/App.test.tsx` · 🔴 94 · #32, #38, #40, #60, #71, #72, #74, #77, #79, #37, #50, #61, #80
- `web/src/App.tsx` · 🔴 94 · #32, #38, #60, #72, #74, #37, #50
- `web/src/api.ts` · 🔴 94 · #32, #38, #40, #60, #71, #72, #74, #79, #50
- `web/src/components/AppFrame.module.css` · 🔴 94 · #32, #38, #74, #77
- `web/src/components/AppFrame.tsx` · 🔴 94 · #32, #38, #60, #72, #74, #77, #37, #61
- `web/src/components/ColorMode.tsx` · 🔴 94 · #32
- `web/src/components/EmptyState.module.css` · 🔴 94 · #32
- `web/src/components/EmptyState.tsx` · 🔴 94 · #32
- `web/src/components/EntryPage.module.css` · 🔴 94 · #32, #37
- `web/src/components/EntryPage.tsx` · 🔴 94 · #32, #37
- `web/src/components/Flow.module.css` · 🔴 94 · #32
- `web/src/components/Flow.tsx` · 🔴 94 · #32
- `web/src/components/GitHubMark.tsx` · 🔴 94 · #32
- `web/src/components/Icon.tsx` · 🔴 94 · #32, #38
- `web/src/components/Loading.module.css` · 🔴 94 · #32
- `web/src/components/Loading.tsx` · 🔴 94 · #32
- `web/src/components/Logo.tsx` · 🔴 94 · #32
- `web/src/components/Problem.tsx` · 🔴 94 · #32
- `web/src/components/StatusText.module.css` · 🔴 94 · #32, #37
- `web/src/components/StatusText.tsx` · 🔴 94 · #32, #37
- `web/src/main.tsx` · 🔴 94 · #32
- `web/src/queries.ts` · 🔴 94 · #32, #38, #40, #60, #71, #50
- `web/src/screens/Home.module.css` · 🔴 94 · #32, #38, #40, #60, #72, #74, #77, #37, #50
- `web/src/screens/Home.tsx` · 🔴 94 · #32, #38, #40, #60, #71, #72, #74, #37, #50
- `web/src/screens/Login.module.css` · 🔴 94 · #32, #37
- `web/src/screens/Login.tsx` · 🔴 94 · #32, #38, #37
- `web/src/screens/Root.tsx` · 🔴 94 · #32, #60, #37, #50
- `web/src/screens/Users.module.css` · 🔴 94 · #32, #50, #61
- `web/src/screens/Users.tsx` · 🔴 94 · #32, #60, #37, #50, #61
- `web/src/screens/Waiting.module.css` · 🔴 94 · #32
- `web/src/screens/Waiting.tsx` · 🔴 94 · #32, #40, #60
- `web/src/styles.css` · 🔴 94 · #32, #37
- `web/src/test/server.ts` · 🔴 94 · #32, #38, #40, #60, #71, #72, #74, #79, #50
- `web/src/test/setup.ts` · 🔴 94 · #32, #79, #50
- `web/src/theme.ts` · 🔴 94 · #32, #38, #37
- `web/tsconfig.json` · 🔴 94 · #32
- `web/vite.config.ts` · 🔴 94 · #32, #60
- `internal/agent/abort_test.go` · 🔴 94 · #36, #51, #41, #67
- `internal/agent/grant_test.go` · 🔴 94 · #36, #51, #60, #41, #67
- `internal/agent/observe_test.go` · 🔴 94 · #36, #51
- `internal/agent/protocol_test.go` · 🔴 94 · #36, #51, #52, #67
- `internal/agent/switch_test.go` · 🔴 94 · #36, #51, #41
- `internal/deploy/replace_test.go` · 🔴 94 · #36, #51, #64
- `internal/deploy/switch.go` · 🔴 94 · #36, #72
- `internal/deploy/switch_test.go` · 🔴 94 · #36
- `internal/queue/outage_test.go` · 🔴 94 · #36, #45, #51, #30, #66
- `internal/remote/commands_db_test.go` · 🔴 94 · #36, #45, #51, #41, #46, #53
- `internal/remote/containers_db_test.go` · 🔴 94 · #36, #38, #45, #51, #41, #46, #67
- `plan/app-instances.md` · 🔴 94 · #36
- `test/e2e/proxyfacts_targets_test.go` · 🔴 94 · #36, #43, #78, #69
- `internal/api/githubtoken.go` · 🔴 94 · #38, #43
- `internal/api/githubtoken_test.go` · 🔴 94 · #38, #45, #51, #43, #46, #68
- `internal/api/repositories.go` · 🔴 94 · #38, #40
- `internal/api/repositories_test.go` · 🔴 94 · #38, #45, #51, #68
- `internal/github/repositories.go` · 🔴 94 · #38, #40, #72
- `internal/github/repositories_test.go` · 🔴 94 · #38, #40, #72, #64
- `internal/secretbox/secretbox.go` · 🔴 94 · #38
- `internal/secretbox/secretbox_test.go` · 🔴 94 · #38
- `internal/store/github_tokens.go` · 🔴 94 · #38, #45
- `internal/store/github_tokens_test.go` · 🔴 94 · #38, #45, #66
- `internal/store/migrations/0013_github_tokens.sql` · 🔴 94 · #38
- `plan/user-onboarding-3-connect-repo.md` · 🔴 94 · #38, #71, #81, #39
- `spec/user-onboarding-3-connect-repo.md` · 🔴 94 · #38, #71, #81
- `web/src/screens/NewApp.module.css` · 🔴 94 · #38, #40
- `web/src/screens/NewApp.tsx` · 🔴 94 · #38, #40, #72, #77, #50
- `internal/api/appwebhook.go` · 🔴 94 · #40, #51
- `internal/api/appwebhook_test.go` · 🔴 94 · #40, #51, #71, #68
- `internal/api/userapps.go` · 🔴 94 · #40, #60, #72
- `internal/api/userapps_test.go` · 🔴 94 · #40, #60, #72, #46, #68
- `internal/api/webhook.go` · 🔴 94 · #40, #51
- `internal/appaccess/access.go` · 🔴 94 · #40, #51, #72
- `internal/appaccess/access_test.go` · 🔴 94 · #40, #51, #54, #72, #64
- `internal/github/app.go` · 🔴 94 · #40
- `internal/github/app_test.go` · 🔴 94 · #40, #51
- `internal/store/apps_test.go` · 🔴 94 · #40, #60, #71, #66
- `internal/store/migrations/0014_user_apps.sql` · 🔴 94 · #40
- `internal/webhook/webhook_test.go` · 🔴 94 · #40
- `plan/user-onboarding-4-app-deploy.md` · 🔴 94 · #40, #71, #81
- `spec/user-onboarding-4-app-deploy.md` · 🔴 94 · #40, #71, #81
- `test/e2e/userapps_test.go` · 🔴 94 · #40, #45, #51, #52, #54, #72, #46, #69
- `web/src/githubSource.ts` · 🔴 94 · #40, #50
- `AGENTS.md` · 🔴 94 · #44, #81, #26, #56, #75
- `test/e2e/proxyfacts_cli_test.go` · 🔴 94 · #44, #43, #78, #69
- `test/e2e/shutdown_test.go` · 🔴 94 · #44, #71, #43, #46
- `internal/queue/redeliver_test.go` · 🔴 94 · #45, #52, #43, #31, #53, #66
- `internal/queue/renew_test.go` · 🔴 94 · #45, #46
- `internal/remote/external_build_recovery_db_test.go` · 🔴 94 · #45, #51, #52, #41, #46, #67
- `internal/remote/outage_db_test.go` · 🔴 94 · #45, #51, #30, #41, #46
- `internal/store/deliveries.go` · 🔴 94 · #45, #28
- `internal/store/deliveries_test.go` · 🔴 94 · #45, #28, #66
- `internal/store/machines_test.go` · 🔴 94 · #45
- `internal/store/store.go` · 🔴 94 · #45, #71, #30, #13
- `internal/store/storetest/clock.go` · 🔴 94 · #45
- `internal/store/storetest/clock_test.go` · 🔴 94 · #45
- `plan/test-decoupling.md` · 🔴 94 · #45, #71, #46
- `.golangci.yml` · 🔴 94 · #51, #71
- `cmd/liftoff-agent/hold.go` · 🔴 94 · #51
- `cmd/liftoff-agent/nohold.go` · 🔴 94 · #51
- `cmd/liftoff-server/database_test.go` · 🔴 94 · #51
- `internal/agent/hold.go` · 🔴 94 · #51
- `internal/agent/hold_test.go` · 🔴 94 · #51, #67
- `internal/agent/nohold.go` · 🔴 94 · #51
- `internal/api/database_test.go` · 🔴 94 · #51
- `internal/appaccess/database_test.go` · 🔴 94 · #51
- `internal/deploy/deploytest/fake.go` · 🔴 94 · #51, #60
- `internal/dockerrt/labels.go` · 🔴 94 · #51
- `internal/dockerrt/testlabels.go` · 🔴 94 · #51
- `internal/kamalproxy/observe_test.go` · 🔴 94 · #51, #72, #64
- `internal/protocol/protocol.go` · 🔴 94 · #51, #60, #71, #72, #79
- `internal/queue/database_test.go` · 🔴 94 · #51
- `internal/remote/database_test.go` · 🔴 94 · #51
- `internal/store/database_test.go` · 🔴 94 · #51
- `internal/store/storetest/proxy.go` · 🔴 94 · #51, #30, #68
- `internal/store/storetest/storetest.go` · 🔴 94 · #51
- `internal/store/storetest/storetest_test.go` · 🔴 94 · #51
- `plan/arch-review-backend.md` · 🔴 94 · #51, #71
- `test/e2e/cluster_test.go` · 🔴 94 · #51, #54, #71, #41, #43, #46, #78, #69
- `test/e2e/relay_test.go` · 🔴 94 · #51, #79, #43, #46
- `internal/agent/commands.go` · 🔴 94 · #52
- `internal/queue/delivery.go` · 🔴 94 · #52, #53
- `internal/remote/queue.go` · 🔴 94 · #52, #60, #72, #79
- `internal/store/migrations/0015_command_ack.sql` · 🔴 94 · #52
- `internal/store/migrations/0016_command_ack_index.sql` · 🔴 94 · #52
- `plan/queue-command-ack.md` · 🔴 94 · #52, #71, #53
- `intent/redeploy-any-deployment.md` · 🔴 94 · #54
- `plan/redeploy-any-deployment.md` · 🔴 94 · #54
- `spec/local-deploy-rollback.md` · 🔴 94 · #54, #71, #27
- `spec/redeploy-any-deployment.md` · 🔴 94 · #54
- `internal/agent/retire.go` · 🔴 94 · #60, #71, #72
- `internal/agent/retire_hold_test.go` · 🔴 94 · #60
- `internal/agent/retire_test.go` · 🔴 94 · #60, #71, #67
- `internal/api/adminapps.go` · 🔴 94 · #60
- `internal/api/adminapps_test.go` · 🔴 94 · #60, #71, #68
- `internal/api/buildcancel_test.go` · 🔴 94 · #60
- `internal/dockerrt/retire_test.go` · 🔴 94 · #60, #64
- `internal/kamalproxy/remove_test.go` · 🔴 94 · #60, #64
- `internal/queue/offline.go` · 🔴 94 · #60, #71, #72
- `internal/queue/removal_test.go` · 🔴 94 · #60, #71, #72, #66
- `internal/remote/offline.go` · 🔴 94 · #60, #71, #72, #79
- `internal/remote/offline_db_test.go` · 🔴 94 · #60, #71, #72, #67
- `internal/store/migrations/0017_app_removal.sql` · 🔴 94 · #60
- `internal/store/migrations/0018_external_build_start.sql` · 🔴 94 · #60
- `internal/store/migrations/0019_started_commands.sql` · 🔴 94 · #60
- `internal/store/migrations/0020_removal_attempts.sql` · 🔴 94 · #60
- `plan/user-onboarding-5-app-removal.md` · 🔴 94 · #60, #71, #81, #61
- `spec/user-onboarding-5-app-removal.md` · 🔴 94 · #60, #71, #81
- `test/e2e/removal_test.go` · 🔴 94 · #60, #69
- `web/src/components/AppStatus.tsx` · 🔴 94 · #60, #72
- `web/src/components/FormDialog.module.css` · 🔴 94 · #60
- `web/src/components/FormDialog.tsx` · 🔴 94 · #60
- `web/src/screens/AdminApps.module.css` · 🔴 94 · #60, #61
- `web/src/screens/AdminApps.tsx` · 🔴 94 · #60, #71, #61
- `web/src/screens/DeleteAppDialog.tsx` · 🔴 94 · #60, #61
- `web/src/screens/adminAppsQueries.ts` · 🔴 94 · #60, #71
- `web/src/screens/usePager.tsx` · 🔴 94 · #60
- `.github/scripts/release.sh` · 🔴 94 · #71, #57, #58
- `intent/app-version-out-of-iac.md` · 🔴 94 · #71, #57
- `internal/store/timeouts_test.go` · 🔴 94 · #71, #41
- `plan/app-version-out-of-iac.md` · 🔴 94 · #71, #57, #58
- `plan/cloud-deploy-2-server.md` · 🔴 94 · #71, #4, #27
- `plan/cloud-deploy-6-image-release.md` · 🔴 94 · #71, #23, #27
- `plan/go-test-cleanup.md` · 🔴 94 · #71, #41
- `plan/local-deploy-rollback.md` · 🔴 94 · #71, #27
- `plan/user-onboarding-2-web-release.md` · 🔴 94 · #71, #81, #33, #39
- `spec/cloud-deploy-2-server.md` · 🔴 94 · #71, #81, #4
- `spec/cloud-deploy-6-image-release.md` · 🔴 94 · #71, #81, #23
- `spec/user-onboarding-2-web-release.md` · 🔴 94 · #71, #81, #33
- `.gitleaksignore` · 🔴 94 · #72, #79
- `internal/api/userdeploy.go` · 🔴 94 · #72
- `internal/api/userdeploy_test.go` · 🔴 94 · #72, #74
- `internal/awsbuild/testclients.go` · 🔴 94 · #72
- `internal/deploy/reason.go` · 🔴 94 · #72, #76
- `internal/deploy/reason_test.go` · 🔴 94 · #72, #76
- `internal/deploy/redact.go` · 🔴 94 · #72, #76, #79
- `internal/deploy/redact_test.go` · 🔴 94 · #72, #76, #79
- `internal/queue/buildlimit.go` · 🔴 94 · #72
- `internal/queue/buildlimit_test.go` · 🔴 94 · #72
- `internal/remote/buildlimit_db_test.go` · 🔴 94 · #72
- `internal/remote/reason_codebuild_db_test.go` · 🔴 94 · #72, #76
- `internal/remote/reason_db_test.go` · 🔴 94 · #72, #74, #76
- `internal/remote/userapi_db_test.go` · 🔴 94 · #72
- `internal/store/limits.go` · 🔴 94 · #72
- `internal/store/limits_test.go` · 🔴 94 · #72
- `internal/store/migrations/0021_app_status.sql` · 🔴 94 · #72
- `plan/user-onboarding-6-app-status.md` · 🔴 94 · #72, #81
- `spec/user-onboarding-6-app-status.md` · 🔴 94 · #72, #81
- `test/e2e/appstatus_test.go` · 🔴 94 · #72, #74, #79
- `web/src/components/BuildUsage.module.css` · 🔴 94 · #72, #74
- `web/src/components/BuildUsage.tsx` · 🔴 94 · #72, #74
- `web/src/components/DeploymentReason.module.css` · 🔴 94 · #72, #74
- `web/src/components/DeploymentReason.tsx` · 🔴 94 · #72, #74
- `web/src/deploymentText.ts` · 🔴 94 · #72, #74, #77, #79
- `web/src/screens/AppDetail.module.css` · 🔴 94 · #72, #74, #77
- `web/src/screens/AppDetail.tsx` · 🔴 94 · #72, #74, #77
- `web/src/screens/appDetailQueries.ts` · 🔴 94 · #72, #74
- `web/src/screens/newAppQueries.ts` · 🔴 94 · #72, #50
- `intent/deploy-history.md` · 🔴 94 · #74, #81
- `internal/api/userhistory.go` · 🔴 94 · #74, #79
- `internal/api/userhistory_test.go` · 🔴 94 · #74
- `internal/store/migrations/0022_deployments_app_status.sql` · 🔴 94 · #74
- `internal/store/userdeployments.go` · 🔴 94 · #74, #79
- `internal/store/userdeployments_test.go` · 🔴 94 · #74
- `plan/deploy-history-1-list.md` · 🔴 94 · #74, #77, #81
- `spec/deploy-history-1-list.md` · 🔴 94 · #74, #81
- `units/deploy-history.md` · 🔴 94 · #74, #77, #79, #81, #80
- `web/src/components/DeploymentLog.module.css` · 🔴 94 · #74, #77, #79
- `web/src/components/DeploymentLog.tsx` · 🔴 94 · #74, #79, #80
- `web/src/screens/DeploymentDetail.module.css` · 🔴 94 · #74, #77
- `web/src/screens/DeploymentDetail.tsx` · 🔴 94 · #74, #77, #79
- `web/src/screens/Deployments.module.css` · 🔴 94 · #74, #77
- `web/src/screens/Deployments.tsx` · 🔴 94 · #74, #77
- `web/src/screens/deploymentsQueries.ts` · 🔴 94 · #74, #79
- `plan/build-output-redaction.md` · 🔴 94 · #76
- `web/src/components/Select.tsx` · 🔴 94 · #77
- `web/src/deploymentText.test.ts` · 🔴 94 · #77
- `.github/actions/image/action.yml` · 🔴 94 · #79, #23
- `.github/workflows/main-ci.yml` · 🔴 94 · #79, #23, #33, #55, #19
- `cmd/liftoff-buildlog/main.go` · 🔴 94 · #79
- `cmd/liftoff-buildlog/main_test.go` · 🔴 94 · #79
- `cmd/liftoff-server/prune_logs_test.go` · 🔴 94 · #79
- `internal/agent/buildlog.go` · 🔴 94 · #79
- `internal/agent/buildlog_test.go` · 🔴 94 · #79
- `internal/api/buildlogs.go` · 🔴 94 · #79
- `internal/api/buildlogs_test.go` · 🔴 94 · #79
- `internal/awsbuild/build_adapter.sh` · 🔴 94 · #79
- `internal/awsbuild/builder_log_test.go` · 🔴 94 · #79
- `internal/awsbuild/script_log_test.go` · 🔴 94 · #79
- `internal/awsbuild/script_metadata_test.go` · 🔴 94 · #79
- `internal/awsbuild/start_adapter.sh` · 🔴 94 · #79
- `internal/buildscript/build.sh` · 🔴 94 · #79
- `internal/buildscript/buildscript.go` · 🔴 94 · #79
- `internal/buildscript/finish_logs.sh` · 🔴 94 · #79
- `internal/buildscript/start_logs.sh` · 🔴 94 · #79
- `internal/deploy/buildlog.go` · 🔴 94 · #79
- `internal/deploy/buildlog_test.go` · 🔴 94 · #79
- `internal/dockerrt/buildlog_test.go` · 🔴 94 · #79
- `internal/logship/folder.go` · 🔴 94 · #79
- `internal/logship/helper.go` · 🔴 94 · #79
- `internal/logship/http.go` · 🔴 94 · #79
- `internal/logship/run.go` · 🔴 94 · #79
- `internal/logship/run_test.go` · 🔴 94 · #79
- `internal/logship/serve.go` · 🔴 94 · #79
- `internal/logship/serve_test.go` · 🔴 94 · #79
- `internal/logship/shipper.go` · 🔴 94 · #79
- `internal/logship/spool.go` · 🔴 94 · #79
- `internal/queue/buildlog_test.go` · 🔴 94 · #79
- `internal/store/buildlogs.go` · 🔴 94 · #79
- `internal/store/buildlogs_test.go` · 🔴 94 · #79
- `internal/store/migrations/0023_build_logs.sql` · 🔴 94 · #79
- `internal/store/migrations/0024_build_logs_prune_index.sql` · 🔴 94 · #79
- `internal/store/migrations/0025_deployments_pruned_log_stage.sql` · 🔴 94 · #79
- `plan/deploy-history-2-build-logs.md` · 🔴 94 · #79, #81, #80
- `spec/deploy-history-2-build-logs.md` · 🔴 94 · #79, #81, #80
- `web/src/components/DeploymentStages.module.css` · 🔴 94 · #79
- `web/src/components/DeploymentStages.tsx` · 🔴 94 · #79, #80
- `.claude/hooks/on-stop.sh` · 🔴 94 · #81
- `.claude/settings.json` · 🔴 94 · #81
- `.gitattributes` · 🔴 94 · #81
- `.githooks/commit-msg` · 🔴 94 · #81
- `plan/landing-page.md` · 🔴 94 · #81, #39, #37
- `scripts/check.sh` · 🔴 94 · #81
- `spec/cloud-deploy-4-recovery.md` · 🔴 94 · #81
- `.agents/skills/pr-review-setup/references/config.md` · 🔴 94 · #82
- `.github/scripts/publish-image.sh` · 🔴 84 · #23
- `.github/workflows/main-ci-after-merge.yml` · 🔴 84 · #23, #55
- `.github/workflows/pr-ci.yml` · 🔴 84 · #23, #55
- `.github/scripts/upload-web.sh` · 🔴 84 · #33
- `.github/workflows/web-release.yml` · 🔴 84 · #33
- `.github/scripts/changed-groups.sh` · 🔴 84 · #55
- `plan/ci-path-filters.md` · 🔴 84 · #55, #57, #56
- `.github/workflows/release.yml` · 🔴 84 · #57
- `spec/app-version-out-of-iac.md` · 🔴 84 · #57
- `.github/workflows/pr-review.yml` · 🔴 72 · #1
- `.trivyignore.yaml` · 🔴 72 · #22, #34
- `internal/store/migrations/0011_command_app_indexes.sql` · 🔴 72 · #29
- `internal/queue/export_test.go` · 🟠 54 · #30
- `internal/store/pool_test.go` · 🟠 54 · #30, #13, #66
- `web/src/components/AppExample.tsx` · 🟠 54 · #37
- `web/src/components/SiteHeader.module.css` · 🟠 54 · #37
- `web/src/components/SiteHeader.tsx` · 🟠 54 · #37
- `web/src/screens/Landing.module.css` · 🟠 54 · #37
- `web/src/screens/Landing.tsx` · 🟠 54 · #37
- `internal/api/apps_internal_test.go` · 🟠 54 · #41, #68
- `internal/store/export_test.go` · 🟠 54 · #41, #13
- `test/e2e/history_test.go` · 🟠 54 · #41
- `test/e2e/drainwait_test.go` · 🟠 54 · #43, #46, #69
- `test/e2e/interrupt_test.go` · 🟠 54 · #43, #46, #69
- `test/e2e/proxyfacts_pause_test.go` · 🟠 54 · #43, #78
- `plan/arch-review-frontend.md` · 🟠 54 · #50
- `web/src/screens/loaders.ts` · 🟠 54 · #50
- `web/src/screens/usersQueries.ts` · 🟠 54 · #50
- `internal/api/requestlog.go` · 🟠 44 · #4
- `internal/api/apps_fuzz_test.go` · 🟠 44 · #68
- `web/src/components/PageTabs.module.css` · 🟠 32 · #61
- `web/src/components/PageTabs.tsx` · 🟠 32 · #61
- `plan/cloud-deploy-4-recovery.md` · 🟠 30 · #27
- `internal/kamalproxy/shell_test.go` · 🟠 30 · #64
- `internal/webhook/repo_test.go` · 🟠 30 · #64
- `plan/test-audit-fixes.md` · 🟠 30 · #64
- `internal/store/migrate_test.go` · 🟠 30 · #66

## 있었던 일 / History

| PR | 상태 / State | 위험 / Risk | 바뀐 곳 / Files | 의도 / Intent |
| --- | --- | --- | --- | --- |
| #2 feat: 관리 API를 운영자 토큰으로 보호한다 | closed | 🔴 94 | cmd/liftoff-server/main.go, cmd/liftoff-server/main\_test.go, intent/cloud-deploy.md, internal/api/api.go, internal/api/api\_test.go, internal/api/apps\_test.go, internal/api/auth.go, internal/api/auth\_internal\_test.go, internal/api/bodylimit\_test.go, internal/api/requestlimit\_test.go, internal/api/requestlog\_test.go, plan/cloud-deploy-1-api-auth.md, spec/cloud-deploy-1-api-auth.md, test/e2e/auth\_test.go, test/e2e/system\_test.go, units/cloud-deploy.md | \#\# Summary |
| #5 feat: 앱 격리·자원 한도·동시 실행 상한·이미지 정리 | closed | 🔴 94 | README.md, cmd/liftoff-agent/main.go, cmd/liftoff-agent/main\_test.go, cmd/liftoff-server/main.go, cmd/liftoff-server/main\_test.go, docs/operations.md, go.mod, intent/app-isolation-limits.md, internal/agent/agent.go, internal/agent/agent\_test.go, internal/agent/client.go, internal/agent/client\_test.go, internal/agent/limits\_test.go, internal/agent/protocol.go, internal/api/actions.go, internal/api/agent.go, internal/api/limits\_test.go, internal/deploy/deploy.go, internal/dockerrt/builder.go, internal/dockerrt/builder\_test.go, internal/dockerrt/runtime.go, internal/dockerrt/runtime\_test.go, internal/dockerrt/tail.go, internal/dockerrt/tail\_test.go, internal/queue/limits\_test.go, internal/queue/queue.go, internal/queue/queue\_test.go, internal/queue/requests.go, internal/queue/requests\_test.go, internal/queue/turn.go, internal/queue/turn\_test.go, internal/remote/remote.go, internal/remote/runner.go, internal/remote/runner\_db\_test.go, internal/remote/runner\_test.go, internal/store/migrations/0006\_app\_isolation\_limits.sql, plan/app-isolation-limits.md, spec/app-isolation-limits.md, test/e2e/e2e\_test.go, test/e2e/isolation\_test.go, test/e2e/late\_test.go, test/e2e/proxycheck\_test.go, test/e2e/proxyfacts\_test.go, test/e2e/proxyinstance\_test.go, test/e2e/rollback\_test.go, test/e2e/system\_test.go, test/e2e/testdata/sampleapp/main.go | \#\# Summary |
| #6 chore: PR 리뷰 kit과 스킬을 고객 영향 평가 버전으로 갱신 | closed | 🔴 94 | .agents/skills/post-deploy-watch/SKILL.md, .agents/skills/post-deploy-watch/examples/post-deploy-watch.yml, .agents/skills/post-deploy-watch/examples/watch.json, .agents/skills/post-deploy-watch/scripts/watch.py, .agents/skills/pr-review-setup/SKILL.md, .agents/skills/pr-review-setup/kit/hook\_pre\_pr.py, .agents/skills/pr-review-setup/kit/learn.py, .agents/skills/pr-review-setup/kit/pr-review.yml, .agents/skills/pr-review-setup/kit/pull\_request\_template.md, .agents/skills/pr-review-setup/kit/review.py, .agents/skills/pr-review-setup/setup.py, .agents/skills/pr-review/SKILL.md, .agents/skills/pr-review/examples/review.json, .agents/skills/pr-review/kit/review.py, .agents/skills/review-md/SKILL.md, .agents/skills/review-md/examples/eval-case.json, .agents/skills/review-md/kit/learn.py, .agents/skills/review-md/kit/review.py, .claude/skills/post-deploy-watch, .claude/skills/pr-review, .claude/skills/pr-review-setup, .claude/skills/review-md, .github/pr-review/review.py, skills-lock.json | \#\# Summary |
| #7 chore: PR 리뷰 차단 지적 검증 갱신 | closed | 🔴 94 | .agents/skills/pr-review-setup/SKILL.md, .agents/skills/pr-review-setup/kit/learn.py, .agents/skills/pr-review-setup/kit/review.py, .agents/skills/pr-review-setup/setup.py, .agents/skills/pr-review/kit/review.py, .agents/skills/review-md/SKILL.md, .agents/skills/review-md/kit/learn.py, .agents/skills/review-md/kit/review.py, .github/pr-review/config.json, .github/pr-review/learn.py, .github/pr-review/review.py, Dockerfile, go.mod, skills-lock.json | \#\# Summary |
| #8 feat: 브랜치 최신 커밋 수동 배포 | closed | 🔴 94 | README.md, cmd/liftoff-server/main.go, docs/operations.md, internal/agent/agent.go, internal/agent/agent\_test.go, internal/agent/protocol.go, internal/api/actions.go, internal/api/api.go, internal/api/api\_test.go, internal/deploy/deploy.go, internal/deploy/deploy\_test.go, internal/deploy/fake.go, internal/dockerrt/builder.go, internal/dockerrt/builder\_test.go, internal/gitref/sha.go, internal/queue/limits\_test.go, internal/queue/pending\_test.go, internal/queue/queue.go, internal/queue/queue\_test.go, internal/queue/requests.go, internal/queue/requests\_test.go, internal/remote/remote.go, internal/remote/runner.go, internal/remote/runner\_db\_test.go, internal/store/deployments.go, internal/store/migrations/0007\_deploy\_latest.sql, internal/webhook/webhook.go, test/e2e/deploy\_test.go, test/e2e/system\_test.go | \#\# Summary |
| #9 feat: 앱별 헬스체크 및 종료 대기 | closed | 🔴 94 | docs/operations.md, internal/agent/agent.go, internal/agent/protocol.go, internal/agent/timeout\_test.go, internal/agent/timeouts\_test.go, internal/api/api.go, internal/api/api\_test.go, internal/api/apps.go, internal/api/auth\_internal\_test.go, internal/api/timeouts\_test.go, internal/deploy/deploy.go, internal/deploy/deploy\_test.go, internal/deploy/fake.go, internal/dockerrt/runtime.go, internal/dockerrt/stop\_test.go, internal/kamalproxy/kamalproxy.go, internal/kamalproxy/kamalproxy\_test.go, internal/queue/queue.go, internal/queue/requests.go, internal/queue/timeouts\_test.go, internal/queue/turn.go, internal/remote/remote.go, internal/remote/runner.go, internal/remote/runner\_db\_test.go, internal/remote/timeouts\_test.go, internal/store/apps.go, internal/store/migrations/0008\_app\_deploy\_timeouts.sql, test/e2e/apptimeouts\_test.go, test/e2e/e2e\_test.go, test/e2e/testdata/sampleapp/main.go | \#\# Summary |
| #10 feat: 멈춘 서비스 컨테이너 점검 | closed | 🔴 94 | cmd/liftoff-agent/main.go, cmd/liftoff-server/main.go, docs/operations.md, internal/agent/agent.go, internal/agent/container\_test.go, internal/agent/protocol.go, internal/api/apps.go, internal/api/container\_test.go, internal/dockerrt/runtime.go, internal/dockerrt/runtime\_test.go, internal/queue/queue.go, internal/queue/restart\_test.go, internal/queue/turn.go, internal/queue/turn\_test.go, internal/remote/container\_db\_test.go, internal/remote/remote.go, internal/remote/runner.go, internal/remote/runner\_db\_test.go, internal/store/apps.go, internal/store/migrations/0009\_container\_state.sql, test/e2e/containercheck\_test.go, test/e2e/system\_test.go | \#\# Summary |
| #14 feat: 앱 주소 도메인 설정(LIFTOFF\_APP\_DOMAIN)과 클라우드 검증 앱 | closed | 🔴 94 | .github/workflows/checks.yml, cmd/liftoff-server/main.go, cmd/liftoff-server/main\_test.go, docs/design.md, docs/operations.md, intent/cloud-deploy.md, internal/api/api.go, internal/api/api\_test.go, internal/api/apps.go, internal/deploy/host.go, internal/deploy/host\_test.go, internal/queue/queue.go, internal/queue/requests\_test.go, internal/queue/timeouts\_test.go, internal/remote/runner.go, internal/remote/runner\_db\_test.go, plan/cloud-deploy-3-app-vm.md, spec/cloud-deploy-3-app-vm.md, test/cloudverify/.dockerignore, test/cloudverify/Dockerfile, test/cloudverify/README.md, test/cloudverify/app.json, test/cloudverify/go.mod, test/cloudverify/main.go, test/cloudverify/main\_test.go, test/cloudverify/probe.json, test/e2e/proxycheck\_test.go, test/e2e/system\_test.go, units/cloud-deploy.md | \#\# Summary |
| #16 feat: 사용자 앱을 AWS CodeBuild로 빌드하고 ECR 이미지로 배포한다 | closed | 🔴 94 | cmd/liftoff-agent/main.go, cmd/liftoff-server/main.go, cmd/liftoff-server/main\_test.go, docs/design.md, docs/operations.md, go.mod, go.sum, internal/agent/agent.go, internal/agent/pull\_test.go, internal/awsbuild/awsbuild.go, internal/awsbuild/build.sh, internal/awsbuild/builder.go, internal/awsbuild/builder\_test.go, internal/awsbuild/credentials\_test.go, internal/awsbuild/ecr.go, internal/awsbuild/ecr\_test.go, internal/awsbuild/script\_test.go, internal/dockerrt/pull.go, internal/dockerrt/pull\_test.go, internal/dockerrt/runtime.go, internal/dockerrt/runtime\_test.go, internal/queue/external\_build\_test.go, internal/queue/limits\_test.go, internal/queue/queue.go, internal/queue/turn.go, internal/remote/external\_build\_db\_test.go, internal/remote/runner.go, internal/remote/runner\_db\_test.go, internal/store/migrate\_upgrade\_test.go, internal/store/migrations/0010\_external\_build.sql, plan/cloud-deploy-5-build-service.md, spec/cloud-deploy-5-build-service.md, test/cloudverify/README.md, test/cloudverify/buildcases/add-credentials.Dockerfile, test/cloudverify/buildcases/add-docker-api.Dockerfile, test/cloudverify/buildcases/failure.Dockerfile, test/cloudverify/buildcases/host-network.Dockerfile, test/cloudverify/buildcases/insecure.Dockerfile, test/cloudverify/buildcases/packages.Dockerfile, test/cloudverify/buildcases/syntax-frontend.Dockerfile, test/cloudverify/buildcases/timeout.Dockerfile, test/cloudverify/buildspec.yml, test/cloudverify/main.go, test/cloudverify/main\_test.go, test/e2e/isolation\_test.go, test/e2e/late\_test.go, test/e2e/registry\_test.go, units/cloud-deploy.md | \#\# Summary |
| #32 feat: GitHub 가입·로그인과 관리자 승인, 첫 화면을 더한다 | closed | 🔴 94 | .dockerignore, .github/dependabot.yml, .github/workflows/checks.yml, .gitignore, Makefile, cmd/liftoff-server/deliveries.go, cmd/liftoff-server/deliveries\_test.go, cmd/liftoff-server/login.go, cmd/liftoff-server/login\_test.go, cmd/liftoff-server/main.go, cmd/liftoff-server/prune.go, cmd/liftoff-server/prune\_test.go, docs/design.md, docs/operations.md, go.mod, go.sum, intent/user-onboarding.md, internal/api/api.go, internal/api/login.go, internal/api/login\_test.go, internal/api/session.go, internal/api/users.go, internal/api/users\_test.go, internal/github/login.go, internal/github/login\_test.go, internal/store/machines.go, internal/store/migrations/0012\_users\_and\_sessions.sql, internal/store/sessions.go, internal/store/sessions\_test.go, internal/store/users.go, internal/store/users\_test.go, plan/user-onboarding-1-signup-approval.md, spec/user-onboarding-1-signup-approval.md, test/e2e/system\_test.go, units/user-onboarding.md, web/.node-version, web/.npmrc, web/biome.json, web/index.html, web/package-lock.json, web/package.json, web/public/apple-touch-icon.png, web/public/favicon.ico, web/public/favicon.svg, web/public/theme.js, web/src/App.test.tsx, web/src/App.tsx, web/src/api.ts, web/src/components/AppFrame.module.css, web/src/components/AppFrame.tsx, web/src/components/ColorMode.tsx, web/src/components/EmptyState.module.css, web/src/components/EmptyState.tsx, web/src/components/EntryPage.module.css, web/src/components/EntryPage.tsx, web/src/components/Flow.module.css, web/src/components/Flow.tsx, web/src/components/GitHubMark.tsx, web/src/components/Icon.tsx, web/src/components/Loading.module.css, web/src/components/Loading.tsx, web/src/components/Logo.tsx, web/src/components/Problem.tsx, web/src/components/StatusText.module.css, web/src/components/StatusText.tsx, web/src/main.tsx, web/src/queries.ts, web/src/screens/Home.module.css, web/src/screens/Home.tsx, web/src/screens/Login.module.css, web/src/screens/Login.tsx, web/src/screens/Root.tsx, web/src/screens/Users.module.css, web/src/screens/Users.tsx, web/src/screens/Waiting.module.css, web/src/screens/Waiting.tsx, web/src/styles.css, web/src/test/server.ts, web/src/test/setup.ts, web/src/theme.ts, web/tsconfig.json, web/vite.config.ts | \#\# Summary |
| #36 feat: 배포 하나의 컨테이너를 목록으로 다루고 하나씩 교체한다 | closed | 🔴 94 | internal/agent/abort\_test.go, internal/agent/agent.go, internal/agent/agent\_test.go, internal/agent/container\_test.go, internal/agent/grant\_test.go, internal/agent/limits\_test.go, internal/agent/observe\_test.go, internal/agent/protocol.go, internal/agent/protocol\_test.go, internal/agent/switch\_test.go, internal/agent/timeout\_test.go, internal/agent/timeouts\_test.go, internal/deploy/deploy.go, internal/deploy/deploy\_test.go, internal/deploy/fake.go, internal/deploy/replace\_test.go, internal/deploy/switch.go, internal/deploy/switch\_test.go, internal/kamalproxy/kamalproxy.go, internal/kamalproxy/kamalproxy\_test.go, internal/queue/limits\_test.go, internal/queue/outage\_test.go, internal/queue/pending\_test.go, internal/queue/queue.go, internal/queue/queue\_test.go, internal/queue/requests.go, internal/queue/requests\_test.go, internal/queue/restart\_test.go, internal/queue/timeouts\_test.go, internal/queue/turn.go, internal/queue/turn\_test.go, internal/remote/commands\_db\_test.go, internal/remote/containers\_db\_test.go, internal/remote/remote.go, internal/remote/runner.go, internal/remote/runner\_db\_test.go, internal/remote/runner\_test.go, internal/remote/timeouts\_test.go, plan/app-instances.md, test/e2e/proxyfacts\_targets\_test.go, test/e2e/proxyinstance\_test.go | \#\# Summary |
| #38 feat: GitHub 저장소를 연결하고 브랜치를 고르게 한다 | closed | 🔴 94 | cmd/liftoff-server/login.go, cmd/liftoff-server/login\_test.go, cmd/liftoff-server/main.go, docs/design.md, docs/operations.md, go.mod, internal/api/api.go, internal/api/githubtoken.go, internal/api/githubtoken\_test.go, internal/api/login.go, internal/api/login\_test.go, internal/api/repositories.go, internal/api/repositories\_test.go, internal/api/session.go, internal/github/login.go, internal/github/login\_test.go, internal/github/repositories.go, internal/github/repositories\_test.go, internal/remote/containers\_db\_test.go, internal/secretbox/secretbox.go, internal/secretbox/secretbox\_test.go, internal/store/github\_tokens.go, internal/store/github\_tokens\_test.go, internal/store/migrations/0013\_github\_tokens.sql, plan/user-onboarding-3-connect-repo.md, spec/user-onboarding-3-connect-repo.md, test/e2e/system\_test.go, units/user-onboarding.md, web/src/App.test.tsx, web/src/App.tsx, web/src/api.ts, web/src/components/AppFrame.module.css, web/src/components/AppFrame.tsx, web/src/components/Icon.tsx, web/src/queries.ts, web/src/screens/Home.module.css, web/src/screens/Home.tsx, web/src/screens/Login.tsx, web/src/screens/NewApp.module.css, web/src/screens/NewApp.tsx, web/src/test/server.ts, web/src/theme.ts | \#\# Summary |
| #40 feat: 연결한 저장소로 앱을 만들고 push로 자동 배포한다 | closed | 🔴 94 | Dockerfile, cmd/liftoff-server/login.go, cmd/liftoff-server/login\_test.go, cmd/liftoff-server/main.go, docs/design.md, docs/operations.md, internal/api/api.go, internal/api/appwebhook.go, internal/api/appwebhook\_test.go, internal/api/repositories.go, internal/api/session.go, internal/api/userapps.go, internal/api/userapps\_test.go, internal/api/users.go, internal/api/webhook.go, internal/appaccess/access.go, internal/appaccess/access\_test.go, internal/deploy/deploy.go, internal/dockerrt/runtime.go, internal/dockerrt/runtime\_test.go, internal/github/app.go, internal/github/app\_test.go, internal/github/repositories.go, internal/github/repositories\_test.go, internal/queue/queue.go, internal/queue/turn.go, internal/queue/turn\_test.go, internal/remote/runner.go, internal/remote/runner\_test.go, internal/store/apps.go, internal/store/apps\_test.go, internal/store/deployments.go, internal/store/migrations/0014\_user\_apps.sql, internal/store/users.go, internal/webhook/webhook.go, internal/webhook/webhook\_test.go, plan/user-onboarding-4-app-deploy.md, spec/user-onboarding-4-app-deploy.md, test/e2e/e2e\_test.go, test/e2e/system\_test.go, test/e2e/testdata/sampleapp/main.go, test/e2e/userapps\_test.go, units/user-onboarding.md, web/src/App.test.tsx, web/src/api.ts, web/src/githubSource.ts, web/src/queries.ts, web/src/screens/Home.module.css, web/src/screens/Home.tsx, web/src/screens/NewApp.module.css, web/src/screens/NewApp.tsx, web/src/screens/Waiting.tsx, web/src/test/server.ts | \#\# Summary |
| #44 fix: e2e 실행마다 전용 DB·프록시를 쓰고 타이머 경쟁을 없앤다 | closed | 🔴 94 | .gitignore, AGENTS.md, Makefile, go.mod, go.sum, test/e2e/apptimeouts\_test.go, test/e2e/e2e\_test.go, test/e2e/isolation\_test.go, test/e2e/proxyfacts\_cli\_test.go, test/e2e/proxyfacts\_test.go, test/e2e/rollback\_test.go, test/e2e/shutdown\_test.go, test/e2e/system\_test.go | \#\# Summary |
| #45 feat: 시험이 시각 열을 고치지 않고 시험용 시계로 store·queue의 시각을 지정한다 | closed | 🔴 94 | cmd/liftoff-server/main.go, internal/api/api.go, internal/api/api\_test.go, internal/api/container\_test.go, internal/api/githubtoken\_test.go, internal/api/login\_test.go, internal/api/repositories\_test.go, internal/api/users\_test.go, internal/queue/external\_build\_test.go, internal/queue/limits\_test.go, internal/queue/outage\_test.go, internal/queue/pending\_test.go, internal/queue/queue.go, internal/queue/queue\_test.go, internal/queue/redeliver\_test.go, internal/queue/renew\_test.go, internal/queue/requests.go, internal/queue/requests\_test.go, internal/queue/restart\_test.go, internal/queue/timeouts\_test.go, internal/queue/turn.go, internal/queue/turn\_test.go, internal/remote/commands\_db\_test.go, internal/remote/container\_db\_test.go, internal/remote/containers\_db\_test.go, internal/remote/external\_build\_db\_test.go, internal/remote/external\_build\_recovery\_db\_test.go, internal/remote/outage\_db\_test.go, internal/remote/runner\_db\_test.go, internal/remote/runner\_test.go, internal/store/apps.go, internal/store/deliveries.go, internal/store/deliveries\_test.go, internal/store/deployments.go, internal/store/github\_tokens.go, internal/store/github\_tokens\_test.go, internal/store/machines\_test.go, internal/store/migrate\_upgrade\_test.go, internal/store/sessions.go, internal/store/sessions\_test.go, internal/store/store.go, internal/store/storetest/clock.go, internal/store/storetest/clock\_test.go, internal/store/users.go, plan/test-decoupling.md, test/e2e/userapps\_test.go | \#\# Summary |
| #51 fix: 구조 검토의 백엔드 지적을 반영한다 | closed | 🔴 94 | .github/workflows/checks.yml, .golangci.yml, Makefile, cmd/liftoff-agent/hold.go, cmd/liftoff-agent/main.go, cmd/liftoff-agent/nohold.go, cmd/liftoff-server/database\_test.go, cmd/liftoff-server/login.go, cmd/liftoff-server/login\_test.go, cmd/liftoff-server/main.go, cmd/liftoff-server/main\_test.go, docs/operations.md, internal/agent/abort\_test.go, internal/agent/agent.go, internal/agent/agent\_test.go, internal/agent/client.go, internal/agent/container\_test.go, internal/agent/grant\_test.go, internal/agent/hold.go, internal/agent/hold\_test.go, internal/agent/limits\_test.go, internal/agent/nohold.go, internal/agent/observe\_test.go, internal/agent/protocol\_test.go, internal/agent/pull\_test.go, internal/agent/switch\_test.go, internal/agent/timeout\_test.go, internal/agent/timeouts\_test.go, internal/api/agent.go, internal/api/api.go, internal/api/api\_test.go, internal/api/apps\_test.go, internal/api/appwebhook.go, internal/api/appwebhook\_test.go, internal/api/database\_test.go, internal/api/githubtoken\_test.go, internal/api/login\_test.go, internal/api/repositories\_test.go, internal/api/requestlimit\_test.go, internal/api/requestlog\_test.go, internal/api/timeouts\_test.go, internal/api/webhook.go, internal/appaccess/access.go, internal/appaccess/access\_test.go, internal/appaccess/database\_test.go, internal/deploy/deploy\_test.go, internal/deploy/deploytest/fake.go, internal/deploy/replace\_test.go, internal/dockerrt/builder.go, internal/dockerrt/builder\_test.go, internal/dockerrt/labels.go, internal/dockerrt/pull.go, internal/dockerrt/pull\_test.go, internal/dockerrt/runtime.go, internal/dockerrt/runtime\_test.go, internal/dockerrt/tail\_test.go, internal/dockerrt/testlabels.go, internal/github/app\_test.go, internal/kamalproxy/observe\_test.go, internal/protocol/protocol.go, internal/queue/database\_test.go, internal/queue/limits\_test.go, internal/queue/outage\_test.go, internal/queue/pending\_test.go, internal/queue/queue.go, internal/queue/queue\_test.go, internal/queue/turn\_test.go, internal/remote/commands\_db\_test.go, internal/remote/container\_db\_test.go, internal/remote/containers\_db\_test.go, internal/remote/database\_test.go, internal/remote/external\_build\_db\_test.go, internal/remote/external\_build\_recovery\_db\_test.go, internal/remote/outage\_db\_test.go, internal/remote/remote.go, internal/remote/runner.go, internal/remote/runner\_db\_test.go, internal/remote/timeouts\_test.go, internal/store/apps.go, internal/store/database\_test.go, internal/store/storetest/proxy.go, internal/store/storetest/storetest.go, internal/store/storetest/storetest\_test.go, plan/arch-review-backend.md, test/e2e/apptimeouts\_test.go, test/e2e/cluster\_test.go, test/e2e/containercheck\_test.go, test/e2e/deploy\_test.go, test/e2e/e2e\_test.go, test/e2e/proxycheck\_test.go, test/e2e/registry\_test.go, test/e2e/relay\_test.go, test/e2e/system\_test.go, test/e2e/userapps\_test.go | \#\# Summary |
| #52 feat: 명령 받음 상태와 확인 기한으로 재전달을 판단하는 호환 단계 | closed | 🔴 94 | cmd/liftoff-agent/main.go, cmd/liftoff-agent/main\_test.go, cmd/liftoff-server/main.go, docs/operations.md, internal/agent/agent.go, internal/agent/agent\_test.go, internal/agent/client.go, internal/agent/client\_test.go, internal/agent/commands.go, internal/agent/protocol\_test.go, internal/api/actions.go, internal/api/agent.go, internal/api/api.go, internal/queue/delivery.go, internal/queue/external\_build\_test.go, internal/queue/queue.go, internal/queue/redeliver\_test.go, internal/queue/turn.go, internal/queue/turn\_test.go, internal/remote/container\_db\_test.go, internal/remote/external\_build\_db\_test.go, internal/remote/external\_build\_recovery\_db\_test.go, internal/remote/queue.go, internal/remote/remote.go, internal/remote/runner.go, internal/remote/runner\_db\_test.go, internal/remote/runner\_test.go, internal/store/migrate\_upgrade\_test.go, internal/store/migrations/0015\_command\_ack.sql, internal/store/migrations/0016\_command\_ack\_index.sql, plan/queue-command-ack.md, test/e2e/userapps\_test.go | \#\# Summary |
| #54 feat: 끝난 배포 기록은 결과·종류와 관계없이 다시 배포하고 진행 중이면 대기시킨다 | closed | 🔴 94 | docs/operations.md, intent/redeploy-any-deployment.md, internal/api/actions.go, internal/api/api\_test.go, internal/appaccess/access\_test.go, internal/queue/queue\_test.go, internal/queue/requests.go, internal/queue/requests\_test.go, internal/remote/external\_build\_db\_test.go, internal/store/deployments.go, plan/redeploy-any-deployment.md, spec/local-deploy-rollback.md, spec/redeploy-any-deployment.md, test/e2e/cluster\_test.go, test/e2e/rollback\_test.go, test/e2e/userapps\_test.go | \#\# Summary |
| #60 feat: 관리자의 앱 일시 중지·재개와 주인의 앱 삭제 | closed | 🔴 94 | cmd/liftoff-agent/main.go, cmd/liftoff-server/main.go, docs/design.md, docs/operations.md, internal/agent/agent.go, internal/agent/agent\_test.go, internal/agent/client\_test.go, internal/agent/grant\_test.go, internal/agent/retire.go, internal/agent/retire\_hold\_test.go, internal/agent/retire\_test.go, internal/api/actions.go, internal/api/adminapps.go, internal/api/adminapps\_test.go, internal/api/agent.go, internal/api/api.go, internal/api/api\_test.go, internal/api/apps.go, internal/api/apps\_test.go, internal/api/buildcancel\_test.go, internal/api/session.go, internal/api/userapps.go, internal/api/userapps\_test.go, internal/awsbuild/awsbuild.go, internal/awsbuild/builder.go, internal/awsbuild/builder\_test.go, internal/awsbuild/ecr.go, internal/deploy/deploy.go, internal/deploy/deploytest/fake.go, internal/dockerrt/pull.go, internal/dockerrt/pull\_test.go, internal/dockerrt/retire\_test.go, internal/dockerrt/runtime.go, internal/kamalproxy/kamalproxy.go, internal/kamalproxy/remove\_test.go, internal/protocol/protocol.go, internal/queue/offline.go, internal/queue/queue.go, internal/queue/removal\_test.go, internal/queue/requests.go, internal/queue/turn.go, internal/remote/external\_build\_db\_test.go, internal/remote/offline.go, internal/remote/offline\_db\_test.go, internal/remote/queue.go, internal/remote/remote.go, internal/remote/runner.go, internal/remote/runner\_db\_test.go, internal/store/apps.go, internal/store/apps\_test.go, internal/store/deployments.go, internal/store/migrate\_upgrade\_test.go, internal/store/migrations/0017\_app\_removal.sql, internal/store/migrations/0018\_external\_build\_start.sql, internal/store/migrations/0019\_started\_commands.sql, internal/store/migrations/0020\_removal\_attempts.sql, plan/user-onboarding-5-app-removal.md, spec/user-onboarding-5-app-removal.md, test/e2e/removal\_test.go, test/e2e/system\_test.go, units/user-onboarding.md, web/src/App.test.tsx, web/src/App.tsx, web/src/api.ts, web/src/components/AppFrame.tsx, web/src/components/AppStatus.tsx, web/src/components/FormDialog.module.css, web/src/components/FormDialog.tsx, web/src/queries.ts, web/src/screens/AdminApps.module.css, web/src/screens/AdminApps.tsx, web/src/screens/DeleteAppDialog.tsx, web/src/screens/Home.module.css, web/src/screens/Home.tsx, web/src/screens/Root.tsx, web/src/screens/Users.tsx, web/src/screens/Waiting.tsx, web/src/screens/adminAppsQueries.ts, web/src/screens/usePager.tsx, web/src/test/server.ts, web/vite.config.ts | \#\# Summary |
| #71 chore: 옛 운영자 API를 토큰 API로 부르고 낡은 문서를 지금 기능에 맞춘다 | closed | 🔴 94 | .github/scripts/release.sh, .golangci.yml, cmd/liftoff-server/main.go, cmd/liftoff-server/main\_test.go, docs/design.md, docs/operations.md, intent/app-version-out-of-iac.md, intent/cloud-deploy.md, intent/user-onboarding.md, internal/agent/agent.go, internal/agent/retire.go, internal/agent/retire\_test.go, internal/api/adminapps\_test.go, internal/api/api.go, internal/api/api\_test.go, internal/api/apps.go, internal/api/apps\_test.go, internal/api/appwebhook\_test.go, internal/api/auth.go, internal/api/auth\_internal\_test.go, internal/api/limits\_test.go, internal/api/requestlimit\_test.go, internal/api/requestlog\_test.go, internal/api/timeouts\_test.go, internal/api/users\_test.go, internal/dockerrt/pull.go, internal/dockerrt/runtime.go, internal/dockerrt/runtime\_test.go, internal/protocol/protocol.go, internal/queue/offline.go, internal/queue/queue.go, internal/queue/removal\_test.go, internal/queue/requests.go, internal/queue/timeouts\_test.go, internal/queue/turn.go, internal/remote/offline.go, internal/remote/offline\_db\_test.go, internal/store/apps.go, internal/store/apps\_test.go, internal/store/deployments.go, internal/store/store.go, internal/store/timeouts\_test.go, plan/app-isolation-limits.md, plan/app-version-out-of-iac.md, plan/arch-review-backend.md, plan/cloud-deploy-1-api-auth.md, plan/cloud-deploy-2-server.md, plan/cloud-deploy-3-app-vm.md, plan/cloud-deploy-6-image-release.md, plan/go-test-cleanup.md, plan/local-deploy-rollback.md, plan/queue-command-ack.md, plan/test-decoupling.md, plan/user-onboarding-1-signup-approval.md, plan/user-onboarding-2-web-release.md, plan/user-onboarding-3-connect-repo.md, plan/user-onboarding-4-app-deploy.md, plan/user-onboarding-5-app-removal.md, spec/cloud-deploy-1-api-auth.md, spec/cloud-deploy-2-server.md, spec/cloud-deploy-3-app-vm.md, spec/cloud-deploy-6-image-release.md, spec/local-deploy-rollback.md, spec/user-onboarding-1-signup-approval.md, spec/user-onboarding-2-web-release.md, spec/user-onboarding-3-connect-repo.md, spec/user-onboarding-4-app-deploy.md, spec/user-onboarding-5-app-removal.md, test/cloudverify/README.md, test/e2e/auth\_test.go, test/e2e/cluster\_test.go, test/e2e/shutdown\_test.go, test/e2e/system\_test.go, units/cloud-deploy.md, units/user-onboarding.md, web/src/App.test.tsx, web/src/api.ts, web/src/queries.ts, web/src/screens/AdminApps.tsx, web/src/screens/Home.tsx, web/src/screens/adminAppsQueries.ts, web/src/test/server.ts | \#\# Summary |
| #72 feat: 사용자 앱 상태·마지막 배포 이유·다시 배포와 사용자별 빌드 한도 | closed | 🔴 94 | .gitleaksignore, cmd/liftoff-server/login.go, cmd/liftoff-server/login\_test.go, cmd/liftoff-server/main.go, docs/design.md, docs/operations.md, internal/agent/agent.go, internal/agent/agent\_test.go, internal/agent/retire.go, internal/api/actions.go, internal/api/api.go, internal/api/userapps.go, internal/api/userapps\_test.go, internal/api/userdeploy.go, internal/api/userdeploy\_test.go, internal/appaccess/access.go, internal/appaccess/access\_test.go, internal/awsbuild/build.sh, internal/awsbuild/builder.go, internal/awsbuild/builder\_test.go, internal/awsbuild/script\_test.go, internal/awsbuild/testclients.go, internal/deploy/deploy.go, internal/deploy/reason.go, internal/deploy/reason\_test.go, internal/deploy/redact.go, internal/deploy/redact\_test.go, internal/deploy/switch.go, internal/dockerrt/builder.go, internal/dockerrt/builder\_test.go, internal/dockerrt/runtime.go, internal/github/repositories.go, internal/github/repositories\_test.go, internal/kamalproxy/kamalproxy.go, internal/kamalproxy/observe\_test.go, internal/protocol/protocol.go, internal/queue/buildlimit.go, internal/queue/buildlimit\_test.go, internal/queue/offline.go, internal/queue/queue.go, internal/queue/removal\_test.go, internal/queue/requests.go, internal/queue/turn.go, internal/queue/turn\_test.go, internal/remote/buildlimit\_db\_test.go, internal/remote/offline.go, internal/remote/offline\_db\_test.go, internal/remote/queue.go, internal/remote/reason\_codebuild\_db\_test.go, internal/remote/reason\_db\_test.go, internal/remote/remote.go, internal/remote/runner.go, internal/remote/runner\_db\_test.go, internal/remote/userapi\_db\_test.go, internal/store/apps.go, internal/store/deployments.go, internal/store/limits.go, internal/store/limits\_test.go, internal/store/migrate\_upgrade\_test.go, internal/store/migrations/0021\_app\_status.sql, plan/user-onboarding-6-app-status.md, spec/user-onboarding-6-app-status.md, test/e2e/appstatus\_test.go, test/e2e/userapps\_test.go, units/user-onboarding.md, web/src/App.test.tsx, web/src/App.tsx, web/src/api.ts, web/src/components/AppFrame.tsx, web/src/components/AppStatus.tsx, web/src/components/BuildUsage.module.css, web/src/components/BuildUsage.tsx, web/src/components/DeploymentReason.module.css, web/src/components/DeploymentReason.tsx, web/src/deploymentText.ts, web/src/screens/AppDetail.module.css, web/src/screens/AppDetail.tsx, web/src/screens/Home.module.css, web/src/screens/Home.tsx, web/src/screens/NewApp.tsx, web/src/screens/appDetailQueries.ts, web/src/screens/newAppQueries.ts, web/src/test/server.ts | \#\# Summary |
| #74 feat: 배포 이력과 빌드 로그 상세 화면을 더한다 | closed | 🔴 94 | intent/deploy-history.md, internal/api/api.go, internal/api/userdeploy\_test.go, internal/api/userhistory.go, internal/api/userhistory\_test.go, internal/remote/reason\_db\_test.go, internal/store/apps.go, internal/store/migrations/0022\_deployments\_app\_status.sql, internal/store/userdeployments.go, internal/store/userdeployments\_test.go, plan/deploy-history-1-list.md, spec/deploy-history-1-list.md, test/e2e/appstatus\_test.go, units/deploy-history.md, web/src/App.test.tsx, web/src/App.tsx, web/src/api.ts, web/src/components/AppFrame.module.css, web/src/components/AppFrame.tsx, web/src/components/BuildUsage.module.css, web/src/components/BuildUsage.tsx, web/src/components/DeploymentLog.module.css, web/src/components/DeploymentLog.tsx, web/src/components/DeploymentReason.module.css, web/src/components/DeploymentReason.tsx, web/src/deploymentText.ts, web/src/screens/AppDetail.module.css, web/src/screens/AppDetail.tsx, web/src/screens/DeploymentDetail.module.css, web/src/screens/DeploymentDetail.tsx, web/src/screens/Deployments.module.css, web/src/screens/Deployments.tsx, web/src/screens/Home.module.css, web/src/screens/Home.tsx, web/src/screens/appDetailQueries.ts, web/src/screens/deploymentsQueries.ts, web/src/test/server.ts | \#\# Summary |
| #76 feat: 빌드 실패 출력을 아는 비밀값 기준으로 가리고 분류는 가리기 전에 한다 | closed | 🔴 94 | cmd/liftoff-agent/main.go, internal/agent/agent.go, internal/agent/agent\_test.go, internal/awsbuild/build.sh, internal/awsbuild/builder.go, internal/awsbuild/builder\_test.go, internal/awsbuild/script\_test.go, internal/deploy/reason.go, internal/deploy/reason\_test.go, internal/deploy/redact.go, internal/deploy/redact\_test.go, internal/dockerrt/builder.go, internal/dockerrt/builder\_test.go, internal/remote/reason\_codebuild\_db\_test.go, internal/remote/reason\_db\_test.go, plan/build-output-redaction.md | \#\# Summary |
| #77 feat: 배포 화면의 메뉴·선택 상자·상대 시각·상세 배치를 다듬는다 | closed | 🔴 94 | plan/deploy-history-1-list.md, units/deploy-history.md, web/src/App.test.tsx, web/src/components/AppFrame.module.css, web/src/components/AppFrame.tsx, web/src/components/DeploymentLog.module.css, web/src/components/Select.tsx, web/src/deploymentText.test.ts, web/src/deploymentText.ts, web/src/screens/AppDetail.module.css, web/src/screens/AppDetail.tsx, web/src/screens/DeploymentDetail.module.css, web/src/screens/DeploymentDetail.tsx, web/src/screens/Deployments.module.css, web/src/screens/Deployments.tsx, web/src/screens/Home.module.css, web/src/screens/NewApp.tsx | \#\# Summary |
| #79 feat: 배포 상세에서 단계별 상태와 빌드 로그를 본다 | closed | 🔴 94 | .github/actions/image/action.yml, .github/workflows/main-ci.yml, .gitleaksignore, Dockerfile, cmd/liftoff-buildlog/main.go, cmd/liftoff-buildlog/main\_test.go, cmd/liftoff-server/main.go, cmd/liftoff-server/prune.go, cmd/liftoff-server/prune\_logs\_test.go, docs/operations.md, internal/agent/agent.go, internal/agent/buildlog.go, internal/agent/buildlog\_test.go, internal/agent/client.go, internal/api/api.go, internal/api/buildlogs.go, internal/api/buildlogs\_test.go, internal/api/userhistory.go, internal/awsbuild/awsbuild.go, internal/awsbuild/build\_adapter.sh, internal/awsbuild/builder.go, internal/awsbuild/builder\_log\_test.go, internal/awsbuild/script\_log\_test.go, internal/awsbuild/script\_metadata\_test.go, internal/awsbuild/start\_adapter.sh, internal/buildscript/build.sh, internal/buildscript/buildscript.go, internal/buildscript/finish\_logs.sh, internal/buildscript/start\_logs.sh, internal/deploy/buildlog.go, internal/deploy/buildlog\_test.go, internal/deploy/deploy.go, internal/deploy/redact.go, internal/deploy/redact\_test.go, internal/dockerrt/builder.go, internal/dockerrt/buildlog\_test.go, internal/logship/folder.go, internal/logship/helper.go, internal/logship/http.go, internal/logship/run.go, internal/logship/run\_test.go, internal/logship/serve.go, internal/logship/serve\_test.go, internal/logship/shipper.go, internal/logship/spool.go, internal/protocol/protocol.go, internal/queue/buildlog\_test.go, internal/queue/queue.go, internal/remote/offline.go, internal/remote/queue.go, internal/store/apps.go, internal/store/buildlogs.go, internal/store/buildlogs\_test.go, internal/store/deployments.go, internal/store/migrations/0023\_build\_logs.sql, internal/store/migrations/0024\_build\_logs\_prune\_index.sql, internal/store/migrations/0025\_deployments\_pruned\_log\_stage.sql, internal/store/userdeployments.go, plan/deploy-history-2-build-logs.md, spec/deploy-history-2-build-logs.md, test/e2e/appstatus\_test.go, test/e2e/relay\_test.go, test/e2e/testdata/sampleapp/main.go, units/deploy-history.md, web/package-lock.json, web/package.json, web/src/App.test.tsx, web/src/api.ts, web/src/components/DeploymentLog.module.css, web/src/components/DeploymentLog.tsx, web/src/components/DeploymentStages.module.css, web/src/components/DeploymentStages.tsx, web/src/deploymentText.ts, web/src/screens/DeploymentDetail.tsx, web/src/screens/deploymentsQueries.ts, web/src/test/server.ts, web/src/test/setup.ts | \#\# Summary |
| #81 chore: 새 sstack 하네스를 적용하고 작업 문서 규칙을 줄인다 | closed | 🔴 94 | .claude/hooks/on-stop.sh, .claude/settings.json, .gitattributes, .githooks/commit-msg, AGENTS.md, intent/cloud-deploy.md, intent/deploy-history.md, intent/user-onboarding.md, plan/deploy-history-1-list.md, plan/deploy-history-2-build-logs.md, plan/landing-page.md, plan/user-onboarding-1-signup-approval.md, plan/user-onboarding-2-web-release.md, plan/user-onboarding-3-connect-repo.md, plan/user-onboarding-4-app-deploy.md, plan/user-onboarding-5-app-removal.md, plan/user-onboarding-6-app-status.md, scripts/check.sh, spec/cloud-deploy-1-api-auth.md, spec/cloud-deploy-2-server.md, spec/cloud-deploy-3-app-vm.md, spec/cloud-deploy-4-recovery.md, spec/cloud-deploy-5-build-service.md, spec/cloud-deploy-6-image-release.md, spec/deploy-history-1-list.md, spec/deploy-history-2-build-logs.md, spec/user-onboarding-1-signup-approval.md, spec/user-onboarding-2-web-release.md, spec/user-onboarding-3-connect-repo.md, spec/user-onboarding-4-app-deploy.md, spec/user-onboarding-5-app-removal.md, spec/user-onboarding-6-app-status.md, units/cloud-deploy.md, units/deploy-history.md, units/user-onboarding.md | \#\# Summary |
| #82 chore: PR 리뷰 스킬을 새 버전으로 바꾸고 답 길이와 입력 한도를 올린다 | closed | 🔴 94 | .agents/skills/post-deploy-watch/SKILL.md, .agents/skills/pr-review-setup/SKILL.md, .agents/skills/pr-review-setup/kit/learn.py, .agents/skills/pr-review-setup/kit/pr-review.yml, .agents/skills/pr-review-setup/kit/review.py, .agents/skills/pr-review-setup/references/config.md, .agents/skills/pr-review-setup/setup.py, .agents/skills/pr-review/SKILL.md, .agents/skills/pr-review/kit/review.py, .agents/skills/review-md/SKILL.md, .agents/skills/review-md/kit/learn.py, .agents/skills/review-md/kit/review.py, .github/pr-review/config.json, .github/pr-review/learn.py, .github/pr-review/review.py, skills-lock.json | \#\# Summary |
| #23 feat: main-ci가 스캔을 통과한 서버·에이전트 이미지를 게시한다 | closed | 🔴 84 | .github/actions/image/action.yml, .github/pr-review/config.json, .github/scripts/publish-image.sh, .github/workflows/main-ci-after-merge.yml, .github/workflows/main-ci.yml, .github/workflows/pr-ci.yml, docs/operations.md, plan/cloud-deploy-6-image-release.md, spec/cloud-deploy-6-image-release.md, units/cloud-deploy.md | \#\# Summary |
| #33 feat: main-ci가 화면을 GCS에 올리고 커밋을 골라 공개·되돌린다 | closed | 🔴 84 | .github/scripts/upload-web.sh, .github/workflows/checks.yml, .github/workflows/main-ci.yml, .github/workflows/web-release.yml, docs/design.md, docs/operations.md, plan/user-onboarding-2-web-release.md, spec/user-onboarding-2-web-release.md, units/user-onboarding.md | \#\# Summary |
| #55 feat: CI가 바뀐 묶음만 검사하고 main은 바뀐 이미지·화면만 게시한다 | closed | 🔴 84 | .github/scripts/changed-groups.sh, .github/workflows/checks.yml, .github/workflows/main-ci-after-merge.yml, .github/workflows/main-ci.yml, .github/workflows/pr-ci.yml, docs/operations.md, plan/ci-path-filters.md | \#\# Summary |
| #57 feat: 앱 이미지 출시·롤백을 승인 워크플로로 옮긴다 | closed | 🔴 84 | .github/scripts/release.sh, .github/workflows/release.yml, docs/operations.md, intent/app-version-out-of-iac.md, plan/app-version-out-of-iac.md, plan/ci-path-filters.md, spec/app-version-out-of-iac.md | \#\# Summary |
| #1 build(deps): Bump actions/checkout from 4.2.2 to 7.0.1 in the github-actions group across 1 directory | closed | 🔴 72 | .github/workflows/pr-review.yml | Bumps the github-actions group with 1 update in the / directory: \[actions/checkout\](https:​//github.com/actions/checkout). |
| #11 chore: pr-review-setup 스킬을 최신 버전으로 갱신 | closed | 🔴 72 | .agents/skills/pr-review-setup/SKILL.md, skills-lock.json | \#\# Summary |
| #12 ci: 문서(\*.md)만 바꾼 PR은 코드 검사를 건너뛴다 | closed | 🔴 72 | .github/workflows/checks.yml | \#\# Summary |
| #17 chore(deps): bump docker from 29.10.1-cli to 29.10.2-cli | closed | 🔴 72 | Dockerfile | Bumps docker from 29.10.1-cli to 29.10.2-cli. |
| #19 chore(deps): bump the github-actions group across 1 directory with 3 updates | closed | 🔴 72 | .github/workflows/checks.yml, .github/workflows/main-ci.yml | Bumps the github-actions group with 3 updates in the / directory: \[github/codeql-action/init\](https:​//github.com/github/codeql-action), \[github/codeql-action/analyze\](https:​//github.com/github/codeql-action) and \[github/codeql-action/upload-sarif\](https:​//github.com/github/codeql-action). |
| #22 fix: 에이전트 이미지의 docker CLI를 올리고 고친 버전이 없는 buildx 취약점을 기한부로 제외한다 | closed | 🔴 72 | .trivyignore.yaml, Dockerfile | \#\# Summary |
| #26 docs: 지난 업그레이드 기준 설명과 끝난 미결 사항을 지금 상태로 고친다 | closed | 🔴 72 | AGENTS.md, docs/design.md, docs/operations.md, units/cloud-deploy.md | \#\# Summary |
| #28 feat: 7일 지난 웹훅 전달 ID를 하루에 한 번 지운다 | closed | 🔴 72 | cmd/liftoff-server/deliveries.go, cmd/liftoff-server/deliveries\_test.go, cmd/liftoff-server/main.go, internal/store/deliveries.go, internal/store/deliveries\_test.go, internal/store/deployments.go | \#\# Summary |
| #29 feat: 명령 이력이 쌓여도 작업 차례를 빨리 잡게 인덱스를 더하고 조건 순서를 바꾼다 | closed | 🔴 72 | internal/queue/turn.go, internal/store/migrations/0011\_command\_app\_indexes.sql | \#\# Summary |
| #39 docs: 3단위 운영 적용 결과를 적고 단위를 완료로 바꾼다 | closed | 🔴 72 | .github/workflows/checks.yml, plan/landing-page.md, plan/user-onboarding-2-web-release.md, plan/user-onboarding-3-connect-repo.md, units/user-onboarding.md | \#\# Summary |
| #56 docs: intent 범위를 에이전트가 좁히지 않는 규칙을 더하고 CI 경로 필터 4단계를 체크 | closed | 🔴 72 | AGENTS.md, plan/ci-path-filters.md | \#\# Summary |
| #58 fix: 서버 출시가 이미 있는 태그를 API로 옮겨 writer 권한으로 동작하게 한다 | closed | 🔴 72 | .github/scripts/release.sh, plan/app-version-out-of-iac.md | \#\# Summary |
| #75 docs: 작은 작업은 intent·spec 없이 완료 기준을 넣은 plan만 쓴다 | closed | 🔴 72 | AGENTS.md | \#\# Summary |
| #30 fix: DB 연결이 잠깐 끊기거나 멈춰도 진행 중인 배포와 주 루프를 이어 간다 | closed | 🟠 54 | cmd/liftoff-server/main.go, internal/queue/export\_test.go, internal/queue/outage\_test.go, internal/queue/queue.go, internal/queue/requests.go, internal/queue/turn.go, internal/remote/outage\_db\_test.go, internal/remote/runner.go, internal/remote/runner\_db\_test.go, internal/store/pool\_test.go, internal/store/store.go, internal/store/storetest/proxy.go | \#\# Summary |
| #37 feat: 소개용 메인 화면을 만들고 로그인 화면을 /login으로 옮긴다 | closed | 🟠 54 | plan/landing-page.md, units/user-onboarding.md, web/index.html, web/src/App.test.tsx, web/src/App.tsx, web/src/components/AppExample.tsx, web/src/components/AppFrame.tsx, web/src/components/EntryPage.module.css, web/src/components/EntryPage.tsx, web/src/components/SiteHeader.module.css, web/src/components/SiteHeader.tsx, web/src/components/StatusText.module.css, web/src/components/StatusText.tsx, web/src/screens/Home.module.css, web/src/screens/Home.tsx, web/src/screens/Landing.module.css, web/src/screens/Landing.tsx, web/src/screens/Login.module.css, web/src/screens/Login.tsx, web/src/screens/Root.tsx, web/src/screens/Users.tsx, web/src/styles.css, web/src/theme.ts | \#\# Summary |
| #41 fix: 겹치거나 과한 Go 시험을 줄이고 못 잡던 시험을 고친다 | closed | 🟠 54 | cmd/liftoff-server/main\_test.go, internal/agent/abort\_test.go, internal/agent/agent\_test.go, internal/agent/grant\_test.go, internal/agent/switch\_test.go, internal/agent/timeouts\_test.go, internal/api/api\_test.go, internal/api/apps\_internal\_test.go, internal/api/auth\_internal\_test.go, internal/api/requestlog\_test.go, internal/api/timeouts\_test.go, internal/deploy/deploy\_test.go, internal/dockerrt/builder\_test.go, internal/queue/limits\_test.go, internal/queue/queue.go, internal/queue/queue\_test.go, internal/queue/requests\_test.go, internal/queue/restart\_test.go, internal/queue/timeouts\_test.go, internal/queue/turn\_test.go, internal/remote/commands\_db\_test.go, internal/remote/container\_db\_test.go, internal/remote/containers\_db\_test.go, internal/remote/external\_build\_db\_test.go, internal/remote/external\_build\_recovery\_db\_test.go, internal/remote/outage\_db\_test.go, internal/remote/runner\_db\_test.go, internal/remote/timeouts\_test.go, internal/store/export\_test.go, internal/store/timeouts\_test.go, plan/go-test-cleanup.md, test/e2e/cluster\_test.go, test/e2e/history\_test.go, test/e2e/proxycheck\_test.go, test/e2e/proxyfacts\_test.go, test/e2e/rollback\_test.go | \#\# Summary |
| #43 fix: 타이밍에 따라 가끔 실패할 수 있는 시험 25건을 고친다 | closed | 🟠 54 | cmd/liftoff-server/main.go, cmd/liftoff-server/main\_test.go, internal/agent/agent\_test.go, internal/api/api.go, internal/api/githubtoken.go, internal/api/githubtoken\_test.go, internal/queue/redeliver\_test.go, internal/queue/requests\_test.go, internal/queue/restart\_test.go, internal/remote/runner\_db\_test.go, test/e2e/cluster\_test.go, test/e2e/deploy\_test.go, test/e2e/drainwait\_test.go, test/e2e/e2e\_test.go, test/e2e/interrupt\_test.go, test/e2e/late\_test.go, test/e2e/proxycheck\_test.go, test/e2e/proxyfacts\_cli\_test.go, test/e2e/proxyfacts\_pause\_test.go, test/e2e/proxyfacts\_targets\_test.go, test/e2e/proxyfacts\_test.go, test/e2e/proxyinstance\_test.go, test/e2e/relay\_test.go, test/e2e/rollback\_test.go, test/e2e/shutdown\_test.go, test/e2e/system\_test.go, test/e2e/testdata/sampleapp/main.go | \#\# Summary |
| #46 feat: 시험이 DB 내부와 로그 문구 대신 공개 API·시험용 기록으로 판정한다 | closed | 🟠 54 | internal/api/api.go, internal/api/api\_test.go, internal/api/container\_test.go, internal/api/githubtoken\_test.go, internal/api/limits\_test.go, internal/api/login.go, internal/api/login\_test.go, internal/api/userapps\_test.go, internal/api/users\_test.go, internal/dockerrt/runtime\_test.go, internal/queue/limits\_test.go, internal/queue/renew\_test.go, internal/queue/requests\_test.go, internal/queue/restart\_test.go, internal/remote/commands\_db\_test.go, internal/remote/container\_db\_test.go, internal/remote/containers\_db\_test.go, internal/remote/external\_build\_db\_test.go, internal/remote/external\_build\_recovery\_db\_test.go, internal/remote/outage\_db\_test.go, internal/remote/runner.go, internal/remote/runner\_db\_test.go, internal/remote/runner\_test.go, plan/test-decoupling.md, test/e2e/apptimeouts\_test.go, test/e2e/cluster\_test.go, test/e2e/drainwait\_test.go, test/e2e/interrupt\_test.go, test/e2e/isolation\_test.go, test/e2e/late\_test.go, test/e2e/proxycheck\_test.go, test/e2e/relay\_test.go, test/e2e/rollback\_test.go, test/e2e/shutdown\_test.go, test/e2e/system\_test.go, test/e2e/userapps\_test.go | \#\# Summary |
| #50 fix: 구조 검토의 프론트 지적을 반영한다 | closed | 🟠 54 | plan/arch-review-frontend.md, web/src/App.test.tsx, web/src/App.tsx, web/src/api.ts, web/src/githubSource.ts, web/src/queries.ts, web/src/screens/Home.module.css, web/src/screens/Home.tsx, web/src/screens/NewApp.tsx, web/src/screens/Root.tsx, web/src/screens/Users.module.css, web/src/screens/Users.tsx, web/src/screens/loaders.ts, web/src/screens/newAppQueries.ts, web/src/screens/usersQueries.ts, web/src/test/server.ts, web/src/test/setup.ts | \#\# Summary |
| #78 test: e2e에서 겹치는 시험을 합치고 하위 계층 확인은 단위 시험으로 옮긴다 | closed | 🟠 54 | Makefile, cmd/liftoff-server/main.go, cmd/liftoff-server/main\_test.go, internal/api/api\_test.go, internal/queue/requests\_test.go, internal/remote/runner\_db\_test.go, test/e2e/auth\_test.go, test/e2e/cluster\_test.go, test/e2e/deploy\_test.go, test/e2e/isolation\_test.go, test/e2e/proxycheck\_test.go, test/e2e/proxyfacts\_cli\_test.go, test/e2e/proxyfacts\_pause\_test.go, test/e2e/proxyfacts\_targets\_test.go, test/e2e/proxyfacts\_test.go, test/e2e/proxyinstance\_test.go, test/e2e/rollback\_test.go, test/e2e/system\_test.go | \#\# Summary |
| #4 feat: cloud-deploy-2-server — 실제 클라이언트 IP 헤더와 요청 읽기 상한 | closed | 🟠 44 | cmd/liftoff-server/main.go, cmd/liftoff-server/main\_test.go, internal/api/api.go, internal/api/requestlog.go, internal/api/requestlog\_test.go, plan/cloud-deploy-2-server.md, spec/cloud-deploy-2-server.md, units/cloud-deploy.md | \#\# Summary |
| #31 fix: 폴링 응답이 유실돼 에이전트가 모르는 명령을 다음 폴링에서 다시 넘긴다 | closed | 🟠 44 | internal/api/limits\_test.go, internal/queue/queue.go, internal/queue/redeliver\_test.go, internal/remote/runner\_db\_test.go | \#\# Summary |
| #68 fix: api 시험이 저장소 직접 조회와 걸린 시간 대신 공개 API와 응답으로 확인하게 한다 | closed | 🟠 44 | internal/api/adminapps\_test.go, internal/api/apps\_fuzz\_test.go, internal/api/apps\_internal\_test.go, internal/api/apps\_test.go, internal/api/appwebhook\_test.go, internal/api/githubtoken\_test.go, internal/api/login\_test.go, internal/api/repositories\_test.go, internal/api/userapps\_test.go, internal/store/storetest/proxy.go | \#\# Summary |
| #13 fix: DB 연결 풀 기본 상한을 8로 정한다 | closed | 🟠 32 | docs/operations.md, internal/store/export\_test.go, internal/store/pool\_test.go, internal/store/store.go | \#\# Summary |
| #18 chore(deps): bump github.com/moby/moby/client from 0.6.3 to 0.6.4 | closed | 🟠 32 | go.mod, go.sum | Bumps \[github.com/moby/moby/client\](https:​//github.com/moby/moby) from 0.6.3 to 0.6.4. |
| #34 fix: 고친 buildx가 없는 CVE-2026-97050을 이미지 검사 예외에 더한다 | closed | 🟠 32 | .trivyignore.yaml | \#\# Summary |
| #53 feat: 명령 최초 전달부터 수신 확인 기한을 쓰고 옛 시각 비교 경로를 지운다 | closed | 🟠 32 | docs/operations.md, internal/api/limits\_test.go, internal/queue/delivery.go, internal/queue/limits\_test.go, internal/queue/queue.go, internal/queue/redeliver\_test.go, internal/remote/commands\_db\_test.go, internal/remote/runner\_db\_test.go, internal/store/migrate\_upgrade\_test.go, plan/queue-command-ack.md | \#\# Summary |
| #61 fix: 관리자 사용자 앱 화면의 방향키 안내·잘린 버튼·입력 칸을 고치고 문구를 맞춘다 | closed | 🟠 32 | plan/user-onboarding-5-app-removal.md, web/src/App.test.tsx, web/src/components/AppFrame.tsx, web/src/components/PageTabs.module.css, web/src/components/PageTabs.tsx, web/src/screens/AdminApps.module.css, web/src/screens/AdminApps.tsx, web/src/screens/DeleteAppDialog.tsx, web/src/screens/Users.module.css, web/src/screens/Users.tsx | \#\# Summary |
| #80 fix: 단계별 로그 복사 버튼이 어느 로그인지 이름으로 구분한다 | closed | 🟠 32 | plan/deploy-history-2-build-logs.md, spec/deploy-history-2-build-logs.md, units/deploy-history.md, web/src/App.test.tsx, web/src/components/DeploymentLog.tsx, web/src/components/DeploymentStages.tsx | \#\# Summary |
| #27 docs: 끝난 plan은 결정과 실측만 남기고 운영 문서의 목록과 중복을 줄인다 | closed | 🟠 30 | README.md, docs/design.md, docs/operations.md, plan/app-isolation-limits.md, plan/cloud-deploy-1-api-auth.md, plan/cloud-deploy-2-server.md, plan/cloud-deploy-3-app-vm.md, plan/cloud-deploy-4-recovery.md, plan/cloud-deploy-5-build-service.md, plan/cloud-deploy-6-image-release.md, plan/local-deploy-rollback.md, spec/cloud-deploy-1-api-auth.md, spec/local-deploy-rollback.md | \#\# Summary |
| #64 fix: 나머지 internal 시험이 구현 세부와 실제 시간 대신 공개 결과를 확인하게 한다 | closed | 🟠 30 | internal/appaccess/access\_test.go, internal/awsbuild/builder\_test.go, internal/awsbuild/ecr\_test.go, internal/awsbuild/script\_test.go, internal/deploy/deploy\_test.go, internal/deploy/replace\_test.go, internal/dockerrt/builder\_test.go, internal/dockerrt/pull\_test.go, internal/dockerrt/retire\_test.go, internal/dockerrt/runtime\_test.go, internal/dockerrt/tail\_test.go, internal/github/login\_test.go, internal/github/repositories\_test.go, internal/kamalproxy/kamalproxy\_test.go, internal/kamalproxy/observe\_test.go, internal/kamalproxy/remove\_test.go, internal/kamalproxy/shell\_test.go, internal/webhook/repo\_test.go, plan/test-audit-fixes.md | \#\# Summary |
| #66 fix: queue·store 시험이 내부 열과 관찰 시간 대신 공개 호출과 실제 장애 신호로 확인하게 한다 | closed | 🟠 30 | internal/queue/external\_build\_test.go, internal/queue/limits\_test.go, internal/queue/outage\_test.go, internal/queue/pending\_test.go, internal/queue/queue\_test.go, internal/queue/redeliver\_test.go, internal/queue/removal\_test.go, internal/queue/requests\_test.go, internal/queue/restart\_test.go, internal/queue/timeouts\_test.go, internal/queue/turn\_test.go, internal/store/apps\_test.go, internal/store/deliveries\_test.go, internal/store/github\_tokens\_test.go, internal/store/migrate\_test.go, internal/store/pool\_test.go, internal/store/sessions\_test.go | \#\# Summary |
| #67 fix: remote·agent·cmd 시험이 내부 순서·호출 대신 실행 결과와 상태로 확인하게 한다 | closed | 🟠 30 | cmd/liftoff-server/login\_test.go, cmd/liftoff-server/main\_test.go, internal/agent/abort\_test.go, internal/agent/client\_test.go, internal/agent/grant\_test.go, internal/agent/hold\_test.go, internal/agent/limits\_test.go, internal/agent/protocol\_test.go, internal/agent/pull\_test.go, internal/agent/retire\_test.go, internal/agent/timeout\_test.go, internal/agent/timeouts\_test.go, internal/remote/container\_db\_test.go, internal/remote/containers\_db\_test.go, internal/remote/external\_build\_db\_test.go, internal/remote/external\_build\_recovery\_db\_test.go, internal/remote/offline\_db\_test.go, internal/remote/runner\_db\_test.go, internal/remote/runner\_test.go | \#\# Summary |
| #69 fix: e2e·cloudverify 시험이 명령 횟수와 고정 대기 대신 응답·이력·실제 관찰로 판정하게 한다 | closed | 🟠 30 | test/cloudverify/main\_test.go, test/e2e/apptimeouts\_test.go, test/e2e/cluster\_test.go, test/e2e/containercheck\_test.go, test/e2e/deploy\_test.go, test/e2e/drainwait\_test.go, test/e2e/interrupt\_test.go, test/e2e/isolation\_test.go, test/e2e/proxycheck\_test.go, test/e2e/proxyfacts\_cli\_test.go, test/e2e/proxyfacts\_targets\_test.go, test/e2e/proxyinstance\_test.go, test/e2e/registry\_test.go, test/e2e/removal\_test.go, test/e2e/rollback\_test.go, test/e2e/system\_test.go, test/e2e/testdata/sampleapp/main.go, test/e2e/userapps\_test.go | \#\# Summary |
| #21 test: 외부 빌드 중 재시작 복구를 시험하고 4단위를 완료한다 | closed | 🟢 20 | docs/operations.md, internal/remote/external\_build\_recovery\_db\_test.go, internal/remote/runner\_db\_test.go, plan/cloud-deploy-4-recovery.md, spec/cloud-deploy-4-recovery.md, test/cloudverify/README.md, test/cloudverify/main.go, test/cloudverify/main\_test.go, units/cloud-deploy.md | \#\# Summary |
| #65 fix: 화면 시험이 접수 응답·버튼 동작·후속 화면을 실제처럼 확인한다 | closed | 🟢 20 | plan/test-audit-fixes.md, web/src/App.test.tsx, web/src/test/main.test.tsx, web/src/test/server.ts, web/src/test/setup.ts | \#\# Summary |
| #3 docs: 앱에 딸린 서비스 연결을 확장 대상에 넣는다 | closed | 🟢 8 | docs/design.md | \#\# Summary |
| #15 docs: cloud-deploy-3 운영 검증 결과를 plan에 적고 4·5번 체크와 3단위 완료를 표시한다 | closed | 🟢 8 | plan/cloud-deploy-3-app-vm.md, units/cloud-deploy.md | \#\# Summary |
| #20 docs: cloud-deploy 5단위 운영 검증 결과를 적고 완료로 바꾼다 | closed | 🟢 8 | plan/cloud-deploy-5-build-service.md, units/cloud-deploy.md | \#\# Summary |
| #24 docs: 6단위 운영 검증 결과와 이미지 갱신 순서를 적는다 | closed | 🟢 8 | docs/operations.md, plan/cloud-deploy-6-image-release.md | \#\# Summary |
| #25 docs: 6단위(이미지 게시) 검증 결과를 마무리하고 완료로 바꾼다 | closed | 🟢 8 | plan/cloud-deploy-6-image-release.md, units/cloud-deploy.md | \#\# Summary |
| #35 docs: user-onboarding 2단위를 완료로 바꾸고 남은 확인을 적는다 | closed | 🟢 8 | plan/user-onboarding-2-web-release.md, units/user-onboarding.md | \#\# Summary |
| #42 fix: 가끔 실패하던 토큰·롤백 시험과 인증 시험을 고친다 | closed | 🟢 8 | internal/api/auth\_internal\_test.go, internal/api/githubtoken\_test.go, test/e2e/rollback\_test.go | \#\# Summary |
| #47 fix: 프록시 복구 e2e 주석을 바뀐 시나리오에 맞추고 대기 사유 판정을 응답 문구로 되돌린다 | closed | 🟢 8 | internal/api/api\_test.go, test/e2e/proxycheck\_test.go | \#\# Summary |
| #48 docs: 4단위 실제 확인 결과와 운영 App 웹훅 주소 | closed | 🟢 8 | docs/operations.md, plan/user-onboarding-4-app-deploy.md | \#\# Summary |
| #49 docs: 4단위 운영 확인을 적고 완료로 바꾼다 | closed | 🟢 8 | plan/user-onboarding-4-app-deploy.md, units/user-onboarding.md | \#\# Summary |
| #59 docs: app-version-out-of-iac 운영 검증 결과를 기록한다 | closed | 🟢 8 | plan/app-version-out-of-iac.md | \#\# Summary |
| #62 fix: 취소된 배포의 빌드를 멈추는 동작에 e2e 기대를 맞추고 5단위를 마친다 | closed | 🟢 8 | docs/operations.md, plan/user-onboarding-5-app-removal.md, test/e2e/isolation\_test.go, test/e2e/rollback\_test.go, units/user-onboarding.md | \#\# Summary |
| #63 fix: 취소된 빌드를 다루는 e2e가 구현 대신 명세의 결과만 확인하게 한다 | closed | 🟢 8 | plan/user-onboarding-5-app-removal.md, test/e2e/isolation\_test.go, test/e2e/relay\_test.go, test/e2e/rollback\_test.go | \#\# Summary |
| #70 docs: 시험 원칙 점검 plan의 여섯 범위를 끝냈다고 표시하고 남긴 지적을 적는다 | closed | 🟢 8 | plan/test-audit-fixes.md | \#\# Summary |
| #73 docs: user-onboarding 6단위 운영 확인 결과와 단위 완료 | closed | 🟢 8 | plan/queue-command-ack.md, plan/user-onboarding-6-app-status.md, units/user-onboarding.md | \#\# Summary |

## 근거 / Source

PR 82건, 장애 기록 0건, revert 0건 · `sena-1212/liftoff` 열린 PR 전체와 최근 30일 안에 업데이트된 닫힌 PR
