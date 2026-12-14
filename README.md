# AI 客服与工单助手

面向软件售后的 AI 客服工作台。客户可以针对已购产品提问和连续排查，遇到难题时在当前会话转人工。客服接手后与客户在工单内沟通，并可把解决方案整理进知识库。

**Go 业务服务与检索 · Python Agent · MySQL 8**

[部署入口](https://xwp.xwd.info/) · [快速开始](#快速开始) · [项目架构](#架构)

## 界面预览

### 客户工作台

客户按所购版本咨询。切换 PostgreSQL 或 Redis 后，快捷提问随产品更新。回答中的引用可打开原文，排查未解决时可发起转人工。

[![客户工作台，展示 PostgreSQL 18 咨询、手册摘录和快捷提问](docs/screenshots/customer-workspace.webp)](docs/screenshots/customer-workspace.webp)

| 客户工单 | 客服后台 |
| --- | --- |
| [![客户工单详情，显示处理状态及客户和客服的双向留言](docs/screenshots/customer-ticket.webp)](docs/screenshots/customer-ticket.webp) | [![客服工单队列，显示状态筛选、最近客户留言排序和回复区域](docs/screenshots/staff-workspace.webp)](docs/screenshots/staff-workspace.webp) |
| 在「我的工单」查看进度和新回复，直接补充报错或操作步骤。 | 按状态筛选，按最近客户留言对工单排序，并在详情中回复。 |

### 知识库与原文预览

管理员可按产品、版本、章节标题和资料类型浏览。目录显示每个版本的资料数量，PostgreSQL 手册章节还显示原 PDF 页码。录入资料时可批量选择 Markdown 或 PDF 章节，并指定适用版本。

[![知识资料后台，显示 PostgreSQL 和 Redis 版本目录、资料数量及 PostgreSQL 18 章节列表](docs/screenshots/knowledge-library.webp)](docs/screenshots/knowledge-library.webp)

管理员查看原文和客户回查引用时，长章节都在独立阅读窗里滚动。关闭后回到原处，保留筛选和列表位置。

[![PostgreSQL 18 备份与恢复章节的独立阅读窗，顶部显示原 PDF 页码和官网链接](docs/screenshots/knowledge-reader.webp)](docs/screenshots/knowledge-reader.webp)

截图来自实际页面。手册使用 PostgreSQL 和 Redis 官方资料，账号及工单使用演示数据。点击图片可查看原尺寸。

## 核心功能

- **知识问答**：Agent 根据问题检索产品资料、调用工具并给出排查建议。回答支持来源回查与 SSE 流式输出。
- **订单与服务范围**：客户可查看购买记录。咨询和引用原文按有效订单授权到具体产品版本，知识资料在后台指定适用范围。
- **人工工单**：提交后在原会话显示工单卡片。客户和客服均可在办理中留言，结束后仍可查阅。转交时保留问题、已尝试的步骤和相关证据，并记录处理进度。
- **回答反馈与执行排查**：客户可以评价回答或转人工。后台可按执行状态和反馈筛选记录，查看执行耗时、引用来源和执行事件。管理员可以从已解决的工单整理知识草稿、审核发布并验证检索。详见 [客服反馈与知识审核](docs/support-feedback.md)。
- **知识库管理**：按产品版本浏览章节和预览原文，支持粘贴文本、批量上传 Markdown 和 PDF 章节、检索诊断和中断恢复。扫描版 PDF 由 Tesseract 识别简体中文和英文。入库通过租约、心跳和任务记录管理 `parsed → chunked → stored` 各阶段。

## 产品问答与连续排查

客户在同一会话、同一有效授权版本内追问时，系统用最近一个有引用的独立问题定位排查主题。例如先问「导出失败」，接着说「第一步做完了，下一步呢」，系统会在已引用的排查流程里查找第二步。知道上次引用的步骤时，也可以追问「下一步」「上一步」或「这一步」。进度不清楚时，系统会先问已完成到哪里。如果客户说「还是不行」，系统会优先找该主题里尚未展示的资料。没有新依据时，提示补充已尝试的操作和完整报错，也可以转人工。

系统按当前订单重新检索。换会话、切版本或提出新的独立问题时，之前的排查主题不会带入。旧回答没有可确认的版本记录，仍可查看历史，但需先提出一个独立问题建立新的排查上下文。

配置 `backend/.env` 中的 `DEEPSEEK_API_KEY` 后，普通问答和 SSE 共用[受限模型循环](backend/services/scoped_agent.py)。模型服务会收到产品与版本、当前问题、追问对应的原问题及授权手册片段。部署前请确认模型服务可接收这些数据。未配置密钥时仅返回摘录，知识草稿预览不调用对话模型。

- 首检有证据时，模型可直接给出带引用的回答，或通过 `ACTION: search_knowledge 关键词` 在同一批授权候选中补查。最多调用模型 3 轮。定位到具体步骤或同手册备选流程时，模型只解释该片段。
- 引用按本轮注册表校验，按正文首次引用顺序返回来源。模型超时、重复动作或引用不合法时退回首检摘录。没有证据时直接提示补充信息或转人工。
- SSE 在生成与校验后发送 `retrieval`、一个完整正文 `delta` 和 `done`。执行记录可查看模型轮次、检索动作、命中数量及回退原因。

## 架构

```mermaid
flowchart LR
    UI["浏览器 · HTML / JavaScript"] --> Gateway["Go 网关 · 8080"]
    Gateway -->|公开业务 API| Business["Go 业务服务 · 8082"]
    Gateway -->|入库、恢复、诊断| Python["Python Agent · 8000"]
    Gateway -->|检索进度 SSE| Retrieval["Go 检索服务 · 8081"]
    Business -->|内部对话调用| Python
    Python -->|检索、排序、分块| Retrieval
    Business --> MySQL[("MySQL 8")]
    Python --> MySQL
    Python --> Model["模型 API"]
```

| 模块 | 技术 | 职责 |
| --- | --- | --- |
| [go-gateway](go-gateway/) | Go | 提供前端静态页面、API 路由、反向代理、入口限流和健康检查 |
| [go-business](go-business/) | Go | 处理注册登录、令牌、对话与会话持久化、订单、工单、知识库查询和检索设置 |
| [go-retrieval](go-retrieval/) | Go | 执行 BM25、向量与关键词召回融合、排序、MMR 去冗余和入库分块 |
| [backend](backend/) | Python 3.12、FastAPI、SQLAlchemy | 编排 Agent 和模型调用，执行知识入库、租约续期、恢复与诊断 |
| [frontend](frontend/) | HTML、CSS、JavaScript | 提供客户工作台、工单后台、知识库和检索设置页面 |
| [alembic](alembic/) | Alembic、MySQL 8 | 管理 Go 与 Python 共用的数据库结构，SQLite 可用于本地调试和测试 |

公开业务接口固定路由到 Go。Python 的 Agent 接口通过内部令牌鉴权，由 Go 业务服务调用。Python 调用 Go 检索计算失败时仍可以使用本地实现。

## 快速开始

需要 Docker 和 Compose 插件。以下命令在仓库根目录运行。

1. 在项目根目录的 `.env` 中设置共享的 JWT 密钥与 Agent 内部令牌。两个值分别生成，且每次重新启动时沿用已有值。

   ```bash
   openssl rand -hex 32
   openssl rand -hex 32
   ```

   ```dotenv
   AI_NEW_JWT_SECRET=<第一条命令的输出>
   AGENT_INTERNAL_TOKEN=<第二条命令的输出>
   ```

2. 配置对话模型。首次配置时复制 [模型配置示例](backend/.env.example)，然后在 `backend/.env` 中填写 `DEEPSEEK_API_KEY`。已有该文件可直接编辑。默认使用关键词检索。启用混合检索时，将 `RETRIEVAL_MODE` 设为 `hybrid`，并单独配置 `EMBEDDING_BASE_URL`、`EMBEDDING_API_KEY` 和 `EMBEDDING_MODEL`。

   ```bash
   cp -n backend/.env.example backend/.env
   ```

3. 构建并启动。Python 容器会先执行 Alembic 迁移，Go 业务服务在 Python 健康检查通过后启动。

   ```bash
   docker compose up -d --build --wait
   docker compose ps
   curl -fsS http://127.0.0.1:8080/health
   ```

4. 打开 [客户工作台](http://127.0.0.1:8080/)。管理员可访问 [工单后台](http://127.0.0.1:8080/admin)、[知识库](http://127.0.0.1:8080/knowledge)和[检索设置](http://127.0.0.1:8080/settings)。首次启动会初始化演示数据，演示账号见 [backend/seed.py](backend/seed.py)。

### 常用配置

| 配置 | 位置 | 用途 |
| --- | --- | --- |
| `AI_NEW_JWT_SECRET` | 根目录 `.env` | Go 与 Python 共用的 JWT 签名密钥 |
| `AGENT_INTERNAL_TOKEN` | 根目录 `.env` | Go 调用 Python Agent 时使用的内部令牌 |
| `MYSQL_DATABASE`、`MYSQL_USER`、`MYSQL_PASSWORD`、`MYSQL_ROOT_PASSWORD` | 根目录 `.env` | MySQL 初始化配置，适用于新建的数据卷 |
| `MYSQL_PUBLISHED_PORT` | 根目录 `.env` | 宿主机连接 MySQL 的端口，默认 `3307`。容器之间使用 `mysql:3306` |
| `DEEPSEEK_API_KEY`、`DEEPSEEK_BASE_URL`、`DEEPSEEK_MODEL` | `backend/.env` | 对话模型 API 配置 |
| `RETRIEVAL_MODE` | `backend/.env` | `keyword` 使用关键词检索，`hybrid` 启用混合检索 |
| `EMBEDDING_BASE_URL`、`EMBEDDING_API_KEY`、`EMBEDDING_MODEL` | `backend/.env` | 独立的 HTTPS E5 向量服务 |

排查启动问题时，用 `docker compose logs --tail=100 gateway go-business backend go-retrieval mysql` 查看各服务日志。网关在线但上游异常时，`/health` 可能仍返回 HTTP 200，需同时检查响应中的状态和上游信息。

仓库中的 Compose 配置包含本地调试端口，并开启了网关 pprof。部署到公网前，请关闭 pprof、限制内部服务端口的访问范围，并更换演示账号口令和数据库默认密码。

## xwp.xwd.info 自动部署

推送到 `main` 后，[部署工作流](.github/workflows/deploy-xwp.yml)会按提交 SHA 构建四个应用镜像，传到部署服务器并替换对应容器。MySQL 数据和检索配置保存在独立数据卷。部署会检查网关与上游服务的健康状态，失败时尝试恢复上一版应用镜像。

上线入口为 [xwp.xwd.info](https://xwp.xwd.info/)。Nginx 负责 HTTPS，网关只绑定宿主机回环地址的 `2080` 端口。服务器上的部署配置在 `/opt/ainew-xwp/.env`，模型配置在 `/opt/ainew-xwp/backend/.env`。GitHub Actions 使用 `XWP_DEPLOY_KEY` 和 `XWP_KNOWN_HOSTS` 连接部署服务器。

线上 Embedding 通过 SSH 隧道访问远端服务。Python 容器通过只读挂载的 Unix Socket 连接宿主机的隧道，并使用服务证书验证 TLS。部署主机的 Socket 中继由 [systemd 单元](deploy/ainew-embedding.socket)维护，`EMBEDDING_CA_FILE` 和 `EMBEDDING_SOCKET` 配置见 [环境变量示例](backend/.env.example)。

## 知识文件上传

管理后台的知识库支持 UTF-8 `.md` / `.markdown` 和 PDF。PDF 先通过 Poppler 提取文字层，再对缺少可用文字的页面用 Tesseract 识别简体中文和英文。入库保存提取后的正文并沿用分块、去重和恢复流程。

单个文件最多 8 MiB，PDF 最多 20 页，提取结果最多 10 万字符。整本手册可按章节转为 Markdown，然后一次选择多个文件批量入库。批量使用文件名作为资料标题，并对所有选中文件使用相同的适用版本。页面逐份提交并显示各文件的结果，可在当前页面按原设置重试失败文件。Docker 后端镜像包含 Poppler、Tesseract 和中英文语言包。源码启动需要将对应工具装在 `PATH`，并为 Tesseract 安装 `chi_sim` 与 `eng` 语言数据。使用 Nginx 时将文件上传和预览路径（`/api/knowledge/ingest/file`、`/api/knowledge/ingest/file/preview`）的 `client_max_body_size` 设为至少 `8m`。

## PostgreSQL 和 Redis 官方资料

每个版本可登记独立的官方资料入口。PostgreSQL 15、16、17、18、19 提供[官方在线手册和完整 PDF](https://www.postgresql.org/docs/manuals/)。Redis 7.2、7.4、8.0、8.2、8.4 提供[对应版本的官方命令参考](https://redis.io/docs/latest/commands/)及版本发布记录。入口条目附上游文档许可，上传后的章节正文可按版本检索和预览。

应用启动并完成数据库迁移后，运行下面的命令导入产品、版本和资料入口。它使用当前后端配置的数据库，Compose 后端镜像需要包含本资料包。

```bash
docker compose exec backend python -m backend.database_support
```

本地演示时可加 `--grant-to customer`，为已有客户创建有效期为 180 天的「测试技术支持授权」。源码环境使用同一模块命令，连接配置需与当前后端一致。重复执行会复用已导入的资料和测试订单，已到期或已取消的测试授权保持原状态。管理员可在「产品与授权」和「知识资料」中查看。客户可切换到获授权的版本，查询该版本的官方手册入口。

## 从 SQLite 导入 MySQL

先停止旧应用的写入并备份 SQLite 文件。目标 MySQL schema 应为空，先建表、再导入，最后启动应用，以避免种子数据占用目标表。以下命令假设已按测试章节创建并激活 Python 虚拟环境，且使用 Compose 的默认本地连接参数。

```bash
docker compose up -d --wait mysql
DB_DRIVER=mysql python -m alembic upgrade head
DB_DRIVER=mysql python -m scripts.import_sqlite_to_mysql /path/to/old-app.db
docker compose up -d --build --wait
```

如修改过 MySQL 配置，宿主机执行迁移时也要设置相应的 `MYSQL_HOST`、`MYSQL_PORT`、`MYSQL_DATABASE`、`MYSQL_USER` 和 `MYSQL_PASSWORD`。这里的 `MYSQL_PORT` 对应 Compose 的 `MYSQL_PUBLISHED_PORT`。如已导出旧的 `DATABASE_URL`，请先清除或改为目标 MySQL 连接，因为该变量优先于 `DB_DRIVER`。

## 开发与测试

Go 模块和 CI 使用 Go 1.27.3，Python CI 使用 3.12。以下命令从仓库根目录执行，无需启动整套 Compose 服务。HTTP 测试会在本机回环地址启动独立进程。

```bash
# Go 服务与竞态检查
(cd go-gateway && go test -race ./...)
(cd go-business && go test -race ./...)
(cd go-retrieval && go test -race ./...)

# Python Agent、入库、恢复与诊断等测试
python3.12 -m venv .venv
source .venv/bin/activate
python -m pip install -r backend/requirements-dev.txt
PYTHONPATH="$PWD" python -m pytest backend/tests -q
```

[CI 工作流](.github/workflows/ci.yml)分别运行三个 Go 模块、Python 测试和知识入库重启恢复测试。重启恢复测试在 CI 中单独作为观察性任务运行。

## 更多文档

- [API 概览](docs/api.md)、[认证](docs/auth-api.md)、[订单](docs/orders-api.md)、[工单](docs/tickets-api.md)
- [Go 网关](go-gateway/README.md)、[Go 业务服务](go-business/README.md)、[Go 检索服务](go-retrieval/README.md)
- [检索评测方法与结果](docs/retrieval-evaluation.md)
- [部署检查、恢复演练与产品授权配置](docs/deployment-checks.md)
