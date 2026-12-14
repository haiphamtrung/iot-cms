# TEMPLATE — render secret trước khi compose up (EMQX KHÔNG interpolate
# ${VAR} env trong URL bridge của file conf import, run 49265358887:
#   secret thật dài 125 ký tự = cả chuỗi literal -> api 401 -> rows=0.
# Render: sed "s/@@INGEST_SHARED_SECRET@@/${INGEST_SHARED_SECRET}/g"
# placeholder MQTT của EMQX (${topic},${payload},${username},...) giữ nguyên.
# Cấu hình tối thiểu cho dev/staging. Auth: HTTP callback về Go API (SPEC §4/ADR-0005).
# Không cấu hình 2 khối authentication/authorization dưới đây thì EMQX mặc định
# cho MỌI client connect + publish topic bất kỳ (bypass token hoàn toàn).

listeners.tcp.default {
  bind = "0.0.0.0:1883"
}

# ---- Data bridge: telemetry -> POST /internal/mqtt-ingest (SPEC §5) ----
# BÀI HỌC (run 49255646796, schema e5.10.6):
#   - rule_engine action KHÔNG hỗ trợ HTTP POST inline. Union actions()
#     chỉ có: string ("webhook:<name>"), builtin republish/console, hoặc
#     user_provided_function {function, args}. Khai method/url/body/headers
#     trực tiếp trong rule -> validation_error unknown_fields.
#   - HTTP egress phải khai trong khối `bridges.webhook` (map name -> config;
#     name là KEY của map, KHÔNG có field type/name trong body —
#     emqx_bridge_schema fields(bridges): hoconsc:map(name, config)),
#     rồi rule action = "webhook:ingest".
#   - authentication backend là `http` KHÔNG phải `http_server`
#     (emqx_auth_http.hrl: ?AUTHN_BACKEND_BIN = <<"http">>); sai backend
#     -> unsupported_mechanism (run 49256620788).
#   - Secret truyền qua query string vì EMQX HTTP action không hỗ trợ
#     custom header; API so bằng constant-time.
bridges.webhook = {
  ingest = {
    # Secret đặt trong BODY, không đặt query string: run 49268358645 debug
    # log "got len=0" — webhook bridge 5.x KHÔNG gửi query string của url
    # (URL chỉ dùng host/path). Body là template EMQX interpolate bình thường.
    url = "http://iotcms-api:8080/internal/mqtt-ingest"
    method = "post"
    headers { "content-type" = "application/json" }
    body = "{\"topic\": \"${topic}\", \"payload\": ${payload}, \"key\": \"@@INGEST_SHARED_SECRET@@\"}"
  }
}

rule_engine {
  rules = {
    telemetry_to_api = {
      sql = "SELECT payload as payload, topic as topic, properties.timestamp as ts FROM \"tenants/+/devices/+/telemetry\""
      actions = [ "webhook:ingest" ]
    }
  }
}

# ---- Authentication: POST /internal/mqtt-auth (Go API verify device token) ----
# Schema 5 (emqx_authn_http_schema): bắt buộc có `method` (get|post),
# thiếu method -> unknown_http_method lúc boot.
authentication = [
  {
    mechanism = "password_based"
    backend = "http"
    method = "post"
    enable = true
    url = "http://iotcms-api:8080/internal/mqtt-auth"
    # Chỉ dùng placeholder được phép cho password_based authn:
    # username, clientid, password, peerhost, peerport, cert_*, zone,
    # client_attrs. proto_*/keepalive/clean_start không có trong authn
    # (warning auth_template_invalid, run 49257543125).
    body {
      username = "${username}"
      password = "${password}"
      clientid = "${clientid}"
      peerhost = "${peerhost}"
    }
  }
]

# ---- Authorization (ACL): POST /internal/mqtt-acl (topic theo tenant/device) ----
# Schema 5 (emqx_authz_http_schema): source http bắt buộc có `method`.
authorization {
  sources = [
    {
      type = "http"
      method = "post"
      enable = true
      url = "http://iotcms-api:8080/internal/mqtt-acl"
      body {
        username = "${username}"
        clientid = "${clientid}"
        topic = "${topic}"
        action = "${action}"
        peerhost = "${peerhost}"
      }
    }
  ]
  deny_action = "ignore"   # log, không ngắt session đang mở (ADR-0005)
}

listeners.ws.default {
  bind = "0.0.0.0:8083"
}

# Dashboard listener: schema 5 là dashboard.listeners.http.bind (không có
# dashboard.bind — unknown_fields lúc boot, run 49255646796).
dashboard.listeners.http.bind = 18083
