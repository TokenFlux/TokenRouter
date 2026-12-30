package architecture

// catalog.go declares supported package roles, internal module relationships,
// and closed dependency lists for technical, leaf and platform packages.

// pureStandard permits in-memory parsing, encoding, Unicode validation, and caller-owned
// streams for pure packages. File and network acquisition require narrower permissions.
const pureStandard = `bufio bytes cmp context crypto/rand crypto/sha256 encoding/base64 encoding/binary encoding/hex encoding/json
encoding/json/jsontext encoding/json/v2 errors fmt io iter maps math net/textproto net/url reflect regexp slices sort strconv strings sync
testing time unicode unicode/utf8 unsafe`

var (
	// The dependency tables list supported module collaboration and library choices.
	// Directory roles and common restrictions remain defined by policy.go.

	roleLibraries = map[string]dependencySet{
		"assembly": {Production: `entgo.io/ent/dialect entgo.io/ent/dialect/sql github.com/gin-gonic/gin github.com/google/uuid
github.com/google/wire github.com/lib/pq github.com/redis/go-redis/v9
go.uber.org/zap golang.org/x/term gopkg.in/yaml.v3`, Tests: `github.com/coder/websocket github.com/stretchr/testify/assert github.com/stretchr/testify/require
github.com/testcontainers/testcontainers-go/modules/postgres
github.com/testcontainers/testcontainers-go/modules/redis
go.uber.org/zap/zaptest/observer modernc.org/sqlite`},
		"core": {Production: `github.com/alitto/pond/v2 github.com/cespare/xxhash/v2 github.com/dgraph-io/ristretto
github.com/go-webauthn/webauthn/protocol github.com/go-webauthn/webauthn/webauthn
github.com/golang-jwt/jwt/v5 github.com/google/uuid
github.com/pquerna/otp github.com/pquerna/otp/totp github.com/robfig/cron/v3
github.com/shopspring/decimal
github.com/tiktoken-go/tokenizer go.uber.org/zap golang.org/x/crypto/bcrypt golang.org/x/image/draw
golang.org/x/image/webp golang.org/x/mod/semver golang.org/x/net/http/httpguts golang.org/x/net/publicsuffix
golang.org/x/sync/errgroup golang.org/x/sync/semaphore golang.org/x/sync/singleflight`, Tests: `github.com/DATA-DOG/go-sqlmock github.com/redis/go-redis/v9 github.com/stretchr/testify/assert
github.com/stretchr/testify/require github.com/testcontainers/testcontainers-go/modules/redis`},
		"fixture": {Production: `entgo.io/ent/dialect entgo.io/ent/dialect/sql github.com/alicebob/miniredis/v2
github.com/gin-gonic/gin github.com/lib/pq github.com/redis/go-redis/v9
github.com/stretchr/testify/require github.com/stretchr/testify/suite
github.com/testcontainers/testcontainers-go/modules/postgres
github.com/testcontainers/testcontainers-go/modules/redis modernc.org/sqlite`, Tests: `github.com/DATA-DOG/go-sqlmock github.com/fxamacker/cbor/v2 github.com/golang-jwt/jwt/v5
github.com/google/uuid github.com/pquerna/otp/totp
github.com/stretchr/testify/assert github.com/stripe/stripe-go/v85`},
		"http": {Production: `github.com/modelcontextprotocol/go-sdk/mcp github.com/google/jsonschema-go/jsonschema github.com/coder/websocket github.com/gin-gonic/gin github.com/gin-gonic/gin/binding
github.com/google/uuid github.com/google/wire
github.com/klauspost/compress/zstd go.uber.org/zap
golang.org/x/net/http/httpguts golang.org/x/net/http2 golang.org/x/sync/singleflight`, Tests: `github.com/alicebob/miniredis/v2 github.com/redis/go-redis/v9 github.com/cespare/xxhash/v2 github.com/stretchr/testify/assert
github.com/stretchr/testify/require go.uber.org/zap/zaptest/observer`},
		"infra": {Production: `github.com/andybalholm/brotli github.com/klauspost/compress/zstd
github.com/lib/pq github.com/redis/go-redis/v9 github.com/refraction-networking/utls
go.uber.org/zap go.uber.org/zap/zapcore
golang.org/x/net/http2 golang.org/x/net/proxy gopkg.in/natefinch/lumberjack.v2`, Tests: `github.com/DATA-DOG/go-sqlmock github.com/alicebob/miniredis/v2 github.com/stretchr/testify/assert
github.com/stretchr/testify/require github.com/testcontainers/testcontainers-go/modules/redis`},
		"postgres": {Production: `entgo.io/ent/dialect entgo.io/ent/dialect/sql entgo.io/ent/dialect/sql/sqljson
github.com/go-webauthn/webauthn/webauthn github.com/google/uuid github.com/lib/pq
golang.org/x/sync/errgroup`, Tests: `github.com/DATA-DOG/go-sqlmock github.com/redis/go-redis/v9 github.com/stretchr/testify/assert
github.com/stretchr/testify/require github.com/stretchr/testify/suite
github.com/testcontainers/testcontainers-go/modules/postgres
github.com/testcontainers/testcontainers-go/modules/redis modernc.org/sqlite`},
		"provider": {Production: `gopkg.in/yaml.v3
github.com/hashicorp/go-plugin github.com/hashicorp/go-plugin/runner github.com/hashicorp/go-hclog
google.golang.org/grpc/... google.golang.org/protobuf/... google.golang.org/genproto/googleapis/rpc/...
github.com/shirou/gopsutil/v4/process golang.org/x/time/rate
github.com/alibabacloud-go/captcha-20230305/client
github.com/alibabacloud-go/darabonba-openapi/v2/utils github.com/alibabacloud-go/tea/dara
github.com/alibabacloud-go/tea/tea github.com/aws/aws-sdk-go-v2/aws
github.com/aws/aws-sdk-go-v2/aws/signer/v4 github.com/aws/aws-sdk-go-v2/config
github.com/aws/aws-sdk-go-v2/credentials github.com/aws/aws-sdk-go-v2/feature/s3/transfermanager
github.com/aws/aws-sdk-go-v2/service/s3 github.com/coder/websocket
github.com/go-webauthn/webauthn/protocol github.com/go-webauthn/webauthn/webauthn
github.com/golang-jwt/jwt/v5 github.com/google/uuid
github.com/redis/go-redis/v9 github.com/robfig/cron/v3 github.com/shirou/gopsutil/v4/cpu
github.com/shirou/gopsutil/v4/host github.com/shirou/gopsutil/v4/disk github.com/shirou/gopsutil/v4/mem github.com/shopspring/decimal
github.com/smartwalle/alipay/v3 github.com/stripe/stripe-go/v85
github.com/stripe/stripe-go/v85/webhook
github.com/tencentcloud/tencentcloud-sdk-go/tencentcloud/captcha/v20190722
github.com/tencentcloud/tencentcloud-sdk-go/tencentcloud/common
github.com/tencentcloud/tencentcloud-sdk-go/tencentcloud/common/profile
github.com/wechatpay-apiv3/wechatpay-go/core
github.com/wechatpay-apiv3/wechatpay-go/core/auth/verifiers
github.com/wechatpay-apiv3/wechatpay-go/core/notify
github.com/wechatpay-apiv3/wechatpay-go/core/option
github.com/wechatpay-apiv3/wechatpay-go/services/payments
github.com/wechatpay-apiv3/wechatpay-go/services/payments/h5
github.com/wechatpay-apiv3/wechatpay-go/services/payments/jsapi
github.com/wechatpay-apiv3/wechatpay-go/services/payments/native
github.com/wechatpay-apiv3/wechatpay-go/services/refunddomestic
github.com/wechatpay-apiv3/wechatpay-go/utils go.uber.org/zap google.golang.org/api/idtoken
google.golang.org/api/option`, Tests: `github.com/gin-gonic/gin github.com/stretchr/testify/assert github.com/stretchr/testify/require
github.com/stretchr/testify/suite github.com/testcontainers/testcontainers-go/modules/redis
golang.org/x/crypto/curve25519 golang.org/x/crypto/nacl/box golang.org/x/net/http2`},
		"pure": {Production: `golang.org/x/mod/semver
golang.org/x/net/http/httpguts golang.org/x/sync/singleflight`, Tests: "github.com/stretchr/testify/assert github.com/stretchr/testify/require"},
		"redis": {Production: "github.com/redis/go-redis/v9", Tests: `github.com/alicebob/miniredis/v2 github.com/stretchr/testify/assert
github.com/stretchr/testify/require github.com/stretchr/testify/suite
github.com/testcontainers/testcontainers-go/modules/redis`},
		"schema": {Production: `entgo.io/ent entgo.io/ent/dialect entgo.io/ent/dialect/entsql entgo.io/ent/dialect/sql
entgo.io/ent/schema entgo.io/ent/schema/edge entgo.io/ent/schema/field entgo.io/ent/schema/index
entgo.io/ent/schema/mixin`, Tests: `entgo.io/ent/dialect/sql/schema entgo.io/ent/entc/load github.com/stretchr/testify/require
modernc.org/sqlite`},
		"upstream": {Production: `github.com/aws/aws-sdk-go-v2/aws github.com/aws/aws-sdk-go-v2/aws/signer/v4
github.com/cespare/xxhash/v2 github.com/coder/websocket github.com/coder/websocket/wsjson
github.com/golang-jwt/jwt/v5 github.com/google/uuid
github.com/redis/go-redis/v9 go.uber.org/zap
golang.org/x/crypto/curve25519 golang.org/x/crypto/nacl/box golang.org/x/mod/semver
golang.org/x/net/html golang.org/x/sync/errgroup`, Tests: `github.com/stretchr/testify/assert github.com/stretchr/testify/require
github.com/stretchr/testify/suite`},
	}

	// Technical entry points keep their own narrow remit. Pure leaves and
	// upstream platforms have independent policies below.
	technicalDependencies = map[string]dependencySet{
		"ent": {Production: `internal/pkg/locale ent/... internal/provider internal/apikey internal/billing internal/billing/pricing internal/egress internal/identity
internal/promotion internal/protocol internal/routing internal/routing/accessview
internal/routing/capability internal/scheduler/policy internal/site`},
		"internal/config": {Production: `internal/config/... internal/identity/authconfig internal/protocol internal/scheduler/policy
internal/server/clientip/policy internal/server/httpconfig`},
		"internal/infra":    {Production: "internal/infra/... internal/pkg/", Tests: "internal/testutil/rediscontainer migrations"},
		"internal/pkg":      {Production: "internal/pkg/..."},
		"internal/protocol": {Production: "internal/protocol/...", Tests: "internal/testutil/assertion"},
		"internal/server": {Production: `internal/apikey/httpapi internal/audit/httpapi internal/identity internal/identity/httpapi
internal/identity/httpapi/authctx internal/infra/telemetry/... internal/pkg/ internal/server/...
internal/settings`, Tests: `internal/provider internal/provider/httpapi internal/provider/provider internal/apikey
internal/apikey/testkit internal/billing internal/billing/httpapi internal/billing/postgres
internal/config internal/egress internal/gateway internal/gateway/clientmeta internal/gateway/httpapi internal/gateway/httpapi/exchange internal/gateway/modeltrace internal/gateway/provider
internal/gateway/provider/credentials internal/gateway/provider/modelinput internal/gateway/provider/selection internal/gateway/provider/transport internal/gateway/requeststate internal/gateway/session
internal/gateway/testkit internal/gateway/tierpolicy internal/identity/authconfig internal/identity/contact internal/identity/testkit
internal/infra/httpclient/... internal/notification internal/ops internal/payment internal/promotion
internal/protocol internal/protocol/openai internal/routing internal/routing/accessview internal/routing/capability
internal/routing/httpapi/dto internal/scheduler internal/settings/httpapi internal/settings/testkit
internal/site internal/team internal/upstream/anthropic internal/upstream/openai internal/usage
internal/usage/httpapi internal/usage/httpapi/ports`},
		"internal/setup": {Production: `internal/config internal/identity internal/infra/telemetry/...
internal/server/httpx internal/setup/...`},
		"internal/testutil": {Production: `ent/... internal/billing internal/gateway/rediscache internal/gateway/session
internal/infra/postgres/... internal/scheduler internal/testutil/... migrations`},
		"internal/web": {Production: "internal/pkg/locale internal/server/httpx internal/server/middleware internal/web/..."},
		"migrations":   {Production: "migrations/...", Tests: "internal/pkg/locale"},
		"internal/upstream": {Production: `internal/infra/httpclient/... internal/infra/telemetry/... internal/pkg/ internal/protocol
internal/protocol/codec/images internal/protocol/convert internal/protocol/gemini internal/protocol/google internal/protocol/ir
internal/protocol/openai internal/protocol/sse internal/protocol/wirejson internal/upstream/...`},
	}

	leafDependencies = map[string]dependencySet{
		"internal/site/content": {Production: "internal/site/content internal/pkg/locale"},
		"internal/pkg/locale":   {Production: "internal/pkg/locale internal/pkg/apperror"},
		"internal/provider/httpapi/dto": {Production: `internal/provider internal/provider/httpapi/dto internal/egress/httpapi/dto internal/routing
internal/routing/accessview internal/routing/httpapi/dto internal/upstream/usageview`, Tests: "internal/routing/capability"},
		"internal/provider/modelrules": {Production: "internal/modelcatalog"},
		"internal/provider/qodermodel": {Production: "internal/modelcatalog", Tests: "internal/provider/modelrules"},
		"internal/provider/transfer":   {Production: "internal/provider/transfer internal/egress"},
		"internal/apikey/httpapi/dto":  {Production: "internal/apikey internal/apikey/httpapi/dto internal/billing internal/routing internal/routing/accessview"},
		"internal/app/bootstrap": {Production: `ent ent/securitysecret internal/app/bootstrap internal/config internal/identity
internal/identity/postgres internal/infra/crypto internal/infra/postgres internal/infra/redis
internal/infra/telemetry/logging internal/pkg/timezone internal/routing/postgres migrations`, Tests: "ent/enttest ent/group ent/runtime internal/billing internal/routing/capability"},
		"internal/app/lifecycle":       {Production: "internal/app/lifecycle"},
		"internal/billing/httpapi/dto": {Production: "internal/billing internal/billing/httpapi/dto internal/identity/contact"},
		"internal/billing/pricing":     {Production: "internal/modelcatalog internal/billing/pricing internal/protocol internal/protocol/openai internal/routing/capability"},
		"internal/egress/httpapi/dto":  {Production: "internal/egress internal/egress/httpapi/dto"},
		"internal/egress/urlpolicy":    {Production: "internal/egress/urlpolicy internal/pkg/ipmatch"},
		"internal/gateway/clientmeta":  {Production: "internal/gateway/clientmeta internal/protocol internal/protocol/anthropic internal/protocol/openai", Tests: "internal/gateway/requeststate"},
		"internal/gateway/execution": {Production: `internal/provider internal/apikey internal/billing internal/gateway/execution
internal/gateway/requeststate internal/protocol internal/routing internal/upstream`},
		"internal/gateway/modeldisplay":     {Production: "internal/gateway/modeldisplay internal/routing/capability"},
		"internal/identity/authconfig":      {Production: "internal/identity/authconfig"},
		"internal/identity/contact":         {Production: "internal/identity/contact"},
		"internal/identity/httpapi/dto":     {Production: "internal/billing/httpapi/dto internal/identity internal/identity/contact internal/identity/httpapi/dto", Tests: "internal/billing"},
		"internal/infra/telemetry/logevent": {Production: "internal/infra/telemetry/logevent"},
		"internal/moderation/contract":      {Production: "internal/moderation/contract"},
		"internal/notification/contract":    {Production: "internal/notification/contract internal/pkg/apperror"},
		"internal/notification/httpapi/dto": {Production: "internal/notification/httpapi/dto"},
		"internal/pkg/apperror":             {Production: "internal/pkg/apperror"},
		"internal/pkg/currency":             {Production: "internal/pkg/currency"},
		"internal/pkg/ipmatch":              {Production: "internal/pkg/ipmatch"},
		"internal/pkg/logredact":            {Production: "internal/pkg/logredact"},
		"internal/pkg/oauthpkce":            {Production: "internal/pkg/oauthpkce"},
		"internal/pkg/pagination":           {Production: "internal/pkg/pagination"},
		"internal/pkg/querycache":           {Production: "internal/pkg/querycache"},
		"internal/pkg/requestcontext":       {Production: "internal/pkg/requestcontext"},
		"internal/pkg/timezone":             {Production: "internal/pkg/timezone"},
		"internal/protocol":                 {Production: "internal/protocol"},
		"internal/protocol/anthropic":       {Production: "internal/protocol internal/protocol/anthropic internal/protocol/wirejson", Tests: "internal/testutil/assertion"},
		"internal/protocol/codec/chat": {Production: `internal/protocol internal/protocol/codec/chat internal/protocol/ir
internal/protocol/openai internal/protocol/sse internal/protocol/wirejson`, Tests: "internal/protocol/testkit"},
		"internal/protocol/codec/generatecontent": {Production: `internal/protocol internal/protocol/codec/generatecontent internal/protocol/gemini
internal/protocol/ir internal/protocol/sse internal/protocol/wirejson`, Tests: "internal/protocol/testkit"},
		"internal/protocol/codec/images": {Production: `internal/protocol internal/protocol/codec/images internal/protocol/ir
internal/protocol/openai internal/protocol/sse internal/protocol/wirejson`, Tests: "internal/protocol/testkit"},
		"internal/protocol/codec/messages": {Production: `internal/protocol internal/protocol/anthropic internal/protocol/codec/messages
internal/protocol/ir internal/protocol/sse internal/protocol/wirejson`, Tests: "internal/protocol/testkit"},
		"internal/protocol/codec/qoderchat": {Production: `internal/protocol internal/protocol/codec/qoderchat internal/protocol/ir
internal/protocol/qoder internal/protocol/sse internal/protocol/wirejson`, Tests: "internal/protocol/testkit"},
		"internal/protocol/codec/responses": {Production: `internal/protocol internal/protocol/codec/responses internal/protocol/ir
internal/protocol/openai internal/protocol/sse internal/protocol/wirejson`, Tests: "internal/protocol/testkit"},
		"internal/protocol/codec/search": {Production: "internal/protocol internal/protocol/codec/search internal/protocol/ir", Tests: "internal/protocol/testkit"},
		"internal/protocol/convert": {Production: `internal/protocol internal/protocol/codec/chat internal/protocol/codec/generatecontent
internal/protocol/codec/images internal/protocol/codec/messages internal/protocol/codec/qoderchat internal/protocol/codec/responses
internal/protocol/codec/search internal/protocol/convert internal/protocol/ir internal/protocol/qoder internal/protocol/sse internal/protocol/wirejson`, Tests: "internal/protocol/testkit"},
		"internal/protocol/systemone":            {Production: "internal/protocol internal/protocol/systemone internal/protocol/wirejson"},
		"internal/protocol/gemini":               {Production: "internal/protocol internal/protocol/gemini"},
		"internal/protocol/google":               {Production: "internal/protocol/google"},
		"internal/protocol/grok":                 {Production: "internal/protocol/grok"},
		"internal/protocol/ir":                   {Production: "internal/protocol internal/protocol/ir", Tests: "internal/protocol/testkit"},
		"internal/protocol/openai":               {Production: "internal/protocol internal/protocol/ir internal/protocol/openai internal/protocol/wirejson"},
		"internal/protocol/qoder":                {Production: "internal/protocol internal/protocol/qoder", Tests: "internal/protocol/testkit"},
		"internal/protocol/sse":                  {Production: "internal/protocol/sse"},
		"internal/protocol/testkit":              {Production: "internal/protocol internal/protocol/ir internal/protocol/sse internal/protocol/testkit"},
		"internal/protocol/testkit/cmd/corpus":   {Production: "internal/protocol/testkit internal/protocol/testkit/cmd/corpus"},
		"internal/protocol/testkit/mockupstream": {Production: "internal/protocol internal/protocol/convert internal/protocol/ir internal/protocol/sse internal/protocol/testkit internal/protocol/testkit/mockupstream"},
		"internal/protocol/wirejson":             {Production: "internal/protocol/wirejson"},
		"internal/routing/accessview":            {Production: "internal/pkg/locale internal/billing/pricing internal/protocol internal/routing/accessview internal/scheduler/policy"},
		"internal/routing/capability":            {Production: "internal/protocol internal/protocol/openai internal/routing/capability"},
		"internal/routing/httpapi/dto": {Production: `internal/pkg/locale internal/modelcatalog internal/billing/pricing internal/protocol internal/routing internal/routing/accessview
internal/routing/httpapi/dto internal/scheduler/policy`, Tests: "internal/billing internal/routing/capability"},
		"internal/routing/modelmap":       {Production: "internal/routing/modelmap"},
		"internal/scheduler/policy":       {Production: "internal/scheduler/policy"},
		"internal/search/contract":        {Production: "internal/search/contract"},
		"internal/server/clientip/policy": {Production: "internal/server/clientip/policy"},
		"internal/server/httpapi/dto":     {Production: "internal/server/httpapi/dto"},
		"internal/server/httpconfig":      {Production: "internal/server/httpconfig"},
		"internal/settings/httpapi/dto": {Production: `internal/gateway/ws internal/pkg/locale internal/provider internal/billing/httpapi internal/creative
internal/gateway/promptpolicy internal/identity internal/identity/httpapi/dto
internal/payment internal/settings/httpapi/dto internal/site/content`},
		"internal/site/httpapi/dto":               {Production: "internal/pkg/locale internal/site/content internal/site/httpapi/dto"},
		"internal/upstream/internal/delivery":     {Production: "internal/protocol/convert internal/protocol/ir internal/protocol/sse internal/upstream internal/upstream/internal/delivery", Tests: "internal/protocol"},
		"internal/upstream/internal/responsebody": {Production: "internal/pkg/logredact internal/upstream/internal/responsebody"},
		"internal/upstream/usagecontract":         {Production: "internal/upstream/usagecontract internal/upstream/usageview"},
		"internal/upstream/usageview":             {Production: "internal/pkg/apperror internal/upstream/usageview"},
		"internal/usage/httpapi/dto": {Production: `internal/apikey internal/apikey/httpapi/dto internal/billing internal/billing/httpapi internal/billing/httpapi/dto
internal/billing/pricing internal/identity internal/identity/httpapi/dto internal/infra/telemetry internal/ops internal/routing
internal/routing/accessview internal/routing/httpapi/dto internal/usage internal/usage/httpapi/dto`},
	}

	platformDependencies = map[string]dependencySet{
		"internal/upstream/opencode": {Production: "internal/upstream/opencode/... internal/upstream/internal/usageclient internal/upstream/usagecontract internal/upstream/usageview"},
		"internal/upstream/jev":      {Production: "internal/infra/httpclient/... internal/protocol internal/protocol/systemone internal/upstream internal/upstream/jev/..."},
		"internal/upstream/anthropic": {Production: `internal/gateway/clientmeta internal/infra/httpclient/... internal/infra/telemetry/... internal/pkg/
internal/protocol internal/protocol/anthropic internal/routing/capability internal/routing/modelmap
internal/protocol/sse
internal/upstream internal/upstream/anthropic/... internal/upstream/internal/delivery internal/upstream/internal/responsebody`, Tests: "internal/testutil/rediscontainer"},
		"internal/upstream/antigravity": {Production: `internal/provider/modelrules internal/modelcatalog internal/infra/httpclient/... internal/infra/telemetry/... internal/pkg/ internal/protocol
internal/protocol/convert internal/protocol/gemini
internal/protocol/google internal/protocol/ir internal/protocol/sse
internal/protocol/wirejson internal/upstream internal/upstream/antigravity/... internal/upstream/internal/delivery internal/upstream/internal/responsebody`, Tests: "internal/protocol/testkit"},
		"internal/upstream/bedrock": {Production: `internal/provider/modelrules internal/modelcatalog internal/infra/telemetry/... internal/protocol internal/protocol/anthropic internal/upstream
internal/upstream/bedrock/...`},
		"internal/upstream/deepseek": {Production: `internal/infra/httpclient/... internal/protocol internal/protocol/wirejson internal/upstream
internal/upstream/deepseek/... internal/upstream/internal/usageclient
internal/upstream/usagecontract internal/upstream/usageview`},
		"internal/upstream/gemini": {Production: `internal/infra/httpclient/... internal/infra/telemetry/... internal/pkg/ internal/protocol
internal/protocol/codec/images internal/protocol/wirejson internal/protocol/convert internal/protocol/gemini
internal/protocol/google internal/protocol/ir internal/protocol/sse internal/upstream internal/upstream/gemini/... internal/upstream/internal/delivery internal/upstream/internal/responsebody`, Tests: "internal/protocol/testkit"},
		"internal/upstream/grok": {Production: `internal/provider/modelrules internal/modelcatalog internal/egress/urlpolicy internal/infra/httpclient/... internal/pkg/ internal/protocol
internal/protocol/codec/images internal/protocol/convert internal/protocol/grok internal/protocol/ir
internal/protocol/openai internal/protocol/sse internal/protocol/wirejson
internal/upstream internal/upstream/grok/... internal/upstream/internal/responsebody internal/upstream/usageview`, Tests: "internal/modelcatalog/testkit"},
		"internal/upstream/kimi": {Production: `internal/upstream/internal/usageclient internal/upstream/kimi/... internal/upstream/usagecontract
internal/upstream/usageview`},
		"internal/upstream/minimax": {Production: `internal/upstream/internal/usageclient internal/upstream/minimax/... internal/upstream/usagecontract
internal/upstream/usageview`},
		"internal/upstream/ollama": {Production: "internal/provider/modelrules internal/modelcatalog internal/protocol/openai internal/upstream/internal/responsebody internal/upstream/ollama/... internal/upstream/usageview"},
		"internal/upstream/openai": {Production: `internal/provider/modelrules internal/modelcatalog internal/egress/urlpolicy internal/gateway/clientmeta internal/infra/httpclient/...
internal/infra/telemetry/... internal/pkg/ internal/protocol
internal/protocol/codec/images internal/protocol/convert internal/protocol/ir internal/protocol/openai
internal/protocol/sse internal/protocol/wirejson internal/upstream
internal/upstream/internal/delivery internal/upstream/internal/responsebody internal/upstream/openai/...`, Tests: "internal/protocol/testkit internal/testutil/assertion"},
		"internal/upstream/qoder": {Production: `internal/provider/modelrules internal/provider/qodermodel internal/modelcatalog internal/infra/httpclient/... internal/infra/telemetry/... internal/pkg/ internal/protocol
internal/protocol/anthropic internal/protocol/convert internal/protocol/ir
internal/protocol/qoder internal/protocol/sse internal/upstream
internal/upstream/internal/delivery internal/upstream/internal/responsebody internal/upstream/qoder/...`, Tests: "internal/protocol/testkit"},
		"internal/upstream/usageprovider": {Production: `internal/protocol/wirejson internal/upstream/internal/usageclient internal/upstream/usagecontract
internal/upstream/usageprovider/... internal/upstream/usageview`, Tests: "internal/infra/httpclient/..."},
		"internal/upstream/vertex": {Production: `internal/infra/httpclient/... internal/protocol/anthropic internal/protocol/google internal/protocol/wirejson
internal/upstream/internal/googleauth internal/upstream/vertex/...`, Tests: "internal/infra/telemetry/..."},
		"internal/upstream/zhipu": {Production: `internal/upstream/internal/usageclient internal/upstream/usagecontract internal/upstream/usageview
internal/upstream/zhipu/...`},
	}
)
