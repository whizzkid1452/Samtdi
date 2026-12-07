# 어엿비·사맛디 운영 진단

Grafana Cloud Loki와 운영 Render 서비스 `samtdi-collaboration`을 연결합니다.

1. Grafana Cloud의 운영 스택에서 해당 스택으로 제한한 `logs:write` 접근 정책 토큰을 발급합니다.
2. Render 서비스의 비밀 환경 변수에 `SAMTDI_LOKI_URL`, `SAMTDI_LOKI_USERNAME`, `SAMTDI_LOKI_TOKEN`을 등록하고 배포합니다. URL은 스택의 Loki HTTPS 주소에 `/loki/api/v1/push`를 붙입니다. Username은 Grafana 로그인 이름 대신 Cloud Logs 인스턴스 ID를 사용합니다.
3. Grafana Dashboards의 Import에서 `production.json`을 가져온 뒤 상단 Loki 선택 메뉴에서 스택의 Cloud Logs 데이터 소스를 선택합니다. 같은 UID(`ayotsam-production`)로 다시 가져오면 동일 대시보드를 갱신할 수 있습니다.
4. `GET /v1/auth/options`를 호출하고 운영 타임라인에서 사맛디 이벤트를 확인합니다. 어엿비에서 사맛디에 로그인하고 프로그램 진단 창의 운영 진단 전송을 켭니다. 데모 프로젝트에서 AI 요청을 보낸 다음, 앱에 표시된 서버 요청 ID를 Grafana 상단에 넣어 서버 응답과 모델 호출 결과를 확인합니다. 요청 ID가 비어 있으면 앱 세션 ID로 조회합니다.

## 처리 계약

- 앱은 네이티브 Bearer 세션으로 `POST /v1/diagnostics/events`에 `{"events":[...]}` 형식의 v2 이벤트를 보냅니다. 최대 32건과 32 KiB까지 허용합니다. 계정별 분당 12회로 제한하고, 총 바이트 예산은 단일 서버 인스턴스에서 두 제품 합산 분당 900 KB입니다.
- 204는 Loki가 수락했거나 같은 이벤트가 최근에 수락되어 사맛디 캐시에 남았다는 뜻입니다. 429와 5xx는 재시도 가능합니다. 캐시는 인스턴스당 최근 5만 건이며 서버 재시작이나 응답 유실 시 동일 이벤트가 재전송될 수 있습니다. 세션 ID와 순번으로 식별합니다.
- 지연 업로드 시간은 Loki 수집 시각이며, 앱 발생 시각은 JSON의 `ts`입니다. 고유 ID는 JSON에만 남습니다. SQL 오류 메시지, 웹 요청 본문, 인증 헤더, 쿼리 문자열은 수집하지 않습니다.
- 대시보드의 요청·세션 필터에는 URL-safe ID 또는 기본값 `.*`을 입력합니다. 사맛디의 Grafana 전송 장애는 Render에서 `server diagnostics delivery failed`, `server diagnostics queue full`, `desktop diagnostics delivery failed`로 확인합니다.
- 롤백할 때는 Render에서 세 Loki 설정을 제거하고 재배포합니다. 앱은 전송 실패를 표시하며 로컬 진단을 계속 기록합니다. 사용자는 프로그램 진단 창에서 수집 동의를 철회할 수 있습니다. 이미 Grafana에 전송한 기록에는 스택 보관 정책이 적용됩니다.
