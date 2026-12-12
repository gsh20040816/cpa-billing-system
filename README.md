# CPA Billing System

轻量单进程账单、Web 面板、同步 Worker 与 Telegram Bot 服务（Go + 内嵌原版 WebUI + SQLite）。

## 核心特性

- **单进程零外部运行时依赖**：Web 服务、CPAMP 增量预聚合 Worker 与 Telegram Bot 合并为一个 `cpa-billing` 二进制，常驻内存数十 MiB。
- **预聚合总账与原始流解耦**：`usage_rollups_hourly` 按 `(hour, pricing_version, api_key, user, pool, auth_index, provider, model, service_tier, long_context, priced, failed)` 直接预聚合，不再在本地持久化百万级 `raw_usage_events` 与 `rated_events`；明细按需只读查询 CPAMP SQLite。
- **内置 Swiss Technical Ledger WebUI**：原生 HTML/CSS/JS 通过 `go:embed` 内嵌，无构建步骤，保留全部成员看板、请求明细、站点状态、上游渠道额度、费率公开、Key 管理、个人详情与后台管理功能。
- **纯 Go Telegram Bot**：零依赖纯 Go 绘制小时级 Token PNG 趋势图（`/chart`），支持内联按键选 Key / 二次确认、自动菜单同步及完整成员/账单管理指令。

## 常用命令

```bash
cpa-billing run --host 0.0.0.0 --port 18417
cpa-billing migrate-v1 <old_billing.sqlite> <new_billing.sqlite>
cpa-billing verify-migration <old_billing.sqlite> <new_billing.sqlite>
```

## 测试与部署

```bash
go vet ./...
go test -race -count=1 ./...
docker compose up -d --build
```
