package identity

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/casdoor/casdoor-go-sdk/casdoorsdk"
	"github.com/golang-jwt/jwt/v4"
)

// fakeCasdoor 模拟账号中心的管理接口，只实现被测方法用到的三个动作。
type fakeCasdoor struct {
	mu      sync.Mutex
	users   map[string]casdoorsdk.User
	added   []casdoorsdk.User
	updated []casdoorsdk.User
	columns []string
	deleted []string
	server  *httptest.Server
}

func newFakeCasdoor(t *testing.T) *fakeCasdoor {
	t.Helper()

	fake := &fakeCasdoor{users: make(map[string]casdoorsdk.User)}
	fake.server = httptest.NewServer(http.HandlerFunc(fake.handle))
	t.Cleanup(fake.server.Close)
	return fake
}

func (f *fakeCasdoor) handle(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	switch strings.TrimPrefix(r.URL.Path, "/api/") {
	case "get-user":
		id := r.URL.Query().Get("id")
		name := id
		if index := strings.LastIndex(id, "/"); index >= 0 {
			name = id[index+1:]
		}

		f.mu.Lock()
		user, exists := f.users[name]
		f.mu.Unlock()

		if !exists {
			io.WriteString(w, `{"status":"error","msg":"the user is not found"}`)
			return
		}
		payload, err := json.Marshal(user)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		io.WriteString(w, `{"status":"ok","data":`+string(payload)+`}`)

	case "add-user":
		user, ok := f.decodeUser(w, r)
		if !ok {
			return
		}
		f.mu.Lock()
		f.added = append(f.added, user)
		f.users[user.Name] = user
		f.mu.Unlock()
		io.WriteString(w, `{"status":"ok","data":"Affected"}`)

	case "update-user":
		user, ok := f.decodeUser(w, r)
		if !ok {
			return
		}
		f.mu.Lock()
		f.updated = append(f.updated, user)
		f.columns = append(f.columns, r.URL.Query().Get("columns"))
		f.users[user.Name] = user
		f.mu.Unlock()
		io.WriteString(w, `{"status":"ok","data":"Affected"}`)

	case "delete-user":
		user, ok := f.decodeUser(w, r)
		if !ok {
			return
		}
		f.mu.Lock()
		delete(f.users, user.Name)
		f.deleted = append(f.deleted, user.Name)
		f.mu.Unlock()
		io.WriteString(w, `{"status":"ok","data":"Affected"}`)

	default:
		io.WriteString(w, `{"status":"error","msg":"unsupported action"}`)
	}
}

func (f *fakeCasdoor) decodeUser(w http.ResponseWriter, r *http.Request) (casdoorsdk.User, bool) {
	var user casdoorsdk.User
	if err := json.NewDecoder(r.Body).Decode(&user); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return casdoorsdk.User{}, false
	}
	return user, true
}

func (f *fakeCasdoor) snapshot() (added, updated []casdoorsdk.User, columns []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]casdoorsdk.User(nil), f.added...),
		append([]casdoorsdk.User(nil), f.updated...),
		append([]string(nil), f.columns...)
}

func (f *fakeCasdoor) provider() *CasdoorProvider {
	client := casdoorsdk.NewClient(f.server.URL, "client-id", "client-secret", "", "built-in", "student-verifier")
	return &CasdoorProvider{client: client, org: "built-in"}
}

// 已绑定账号存在时直接复用，只回写认证标签，不新建账号。
func TestEnsureStudentReusesBoundAccount(t *testing.T) {
	fake := newFakeCasdoor(t)
	fake.users["user_qs38p7"] = casdoorsdk.User{
		Owner:       "built-in",
		Name:        "user_qs38p7",
		DisplayName: "张同学",
		Email:       "2026000001@njust.edu.cn",
	}

	created, initialPassword, err := fake.provider().EnsureStudent(context.Background(), Student{
		StudentID:   "2026000001",
		CasdoorUser: "user_qs38p7",
		Email:       "2026000001@njust.edu.cn",
		DisplayName: "张三",
		Tag:         VerifiedTag,
	})
	if err != nil {
		t.Fatalf("复用既有账号失败: %v", err)
	}
	if created {
		t.Fatal("既有账号不应被标记为新建")
	}
	if initialPassword != "" {
		t.Fatalf("既有账号不应返回初始密码: %q", initialPassword)
	}

	added, updated, columns := fake.snapshot()
	if len(added) != 0 {
		t.Fatalf("不应新建账号，实际新建 %d 个", len(added))
	}
	if len(updated) != 1 {
		t.Fatalf("应回写 1 次，实际 %d 次", len(updated))
	}
	if columns[0] != "tag,isVerified,properties" {
		t.Fatalf("回写列集合错误: %q", columns[0])
	}

	written := updated[0]
	if written.Tag != VerifiedTag || !written.IsVerified {
		t.Fatalf("认证标签未回写: %+v", written)
	}
	if written.Properties["student_id"] != "2026000001" {
		t.Fatalf("学号属性未回写: %+v", written.Properties)
	}
	if written.Properties["verified_by"] != VerifiedBySchoolAuth {
		t.Fatalf("核验来源未回写: %+v", written.Properties)
	}
	if written.Name != "user_qs38p7" {
		t.Fatalf("回写到了错误账号: %q", written.Name)
	}
}

// 本地绑定存在但账号中心查不到该账号时，必须失败而不是按学号另建。
func TestEnsureStudentRefusesToCreateSecondAccount(t *testing.T) {
	fake := newFakeCasdoor(t)

	_, _, err := fake.provider().EnsureStudent(context.Background(), Student{
		StudentID:   "2026000001",
		CasdoorUser: "user_qs38p7",
		Email:       "2026000001@njust.edu.cn",
		Tag:         VerifiedTag,
	})
	if err == nil {
		t.Fatal("绑定账号不存在时应当返回错误")
	}
	if !strings.Contains(err.Error(), "user_qs38p7") {
		t.Fatalf("错误信息应当包含缺失的账号名: %v", err)
	}

	added, updated, _ := fake.snapshot()
	if len(added) != 0 {
		t.Fatalf("不应新建账号，实际新建 %d 个，名称 %q", len(added), added[0].Name)
	}
	if len(updated) != 0 {
		t.Fatalf("不应回写任何账号，实际 %d 次", len(updated))
	}
}

// 未绑定账号的首次登录按学号建号，并写入核验标签与学号属性。
func TestEnsureStudentCreatesAccountForNewStudent(t *testing.T) {
	fake := newFakeCasdoor(t)

	created, initialPassword, err := fake.provider().EnsureStudent(context.Background(), Student{
		StudentID:   "2026000001",
		Email:       "2026000001@njust.edu.cn",
		DisplayName: "张三",
		Tag:         VerifiedTag,
	})
	if err != nil {
		t.Fatalf("新建账号失败: %v", err)
	}
	if !created {
		t.Fatal("首次建号应返回新建标记")
	}
	if len(initialPassword) != 48 {
		t.Fatalf("初始密码应为 48 位十六进制，实际 %q", initialPassword)
	}

	added, _, _ := fake.snapshot()
	if len(added) != 1 {
		t.Fatalf("应新建 1 个账号，实际 %d 个", len(added))
	}
	user := added[0]
	if user.Name != "2026000001" || user.Owner != "built-in" {
		t.Fatalf("新建账号标识错误: %s/%s", user.Owner, user.Name)
	}
	if user.Tag != VerifiedTag || !user.IsVerified || !user.EmailVerified {
		t.Fatalf("新建账号的核验状态错误: %+v", user)
	}
	if user.Properties["student_id"] != "2026000001" || user.Properties["verified_by"] != VerifiedBySchoolAuth {
		t.Fatalf("新建账号的属性错误: %+v", user.Properties)
	}
	if user.Password != initialPassword {
		t.Fatal("返回的初始密码与写入账号的密码不一致")
	}
}

// MarkVerified 按调用方传入的来源写 verified_by，并拒绝非法来源。
func TestMarkVerifiedWritesVerifiedBy(t *testing.T) {
	fake := newFakeCasdoor(t)
	fake.users["wechat_abc"] = casdoorsdk.User{
		Owner: "built-in",
		Name:  "wechat_abc",
		Email: "2026000002@njust.edu.cn",
	}

	if err := fake.provider().MarkVerified(context.Background(), "wechat_abc", "2026000002", VerifiedByEduEmail); err != nil {
		t.Fatalf("回写核验状态失败: %v", err)
	}

	_, updated, _ := fake.snapshot()
	if len(updated) != 1 {
		t.Fatalf("应回写 1 次，实际 %d 次", len(updated))
	}
	if updated[0].Properties["verified_by"] != VerifiedByEduEmail {
		t.Fatalf("核验来源错误: %+v", updated[0].Properties)
	}
	if updated[0].Properties["student_id"] != "2026000002" {
		t.Fatalf("学号属性错误: %+v", updated[0].Properties)
	}
	if !updated[0].IsVerified || updated[0].Tag != VerifiedTag {
		t.Fatalf("核验标签错误: %+v", updated[0])
	}

	if err := fake.provider().MarkVerified(context.Background(), "wechat_abc", "2026000002", "student_verifier"); err == nil {
		t.Fatal("非法核验来源应当被拒绝")
	}
}

// 合并时撤销临时账号的核验标记、学号属性与社交绑定，同时保留无关属性。
func TestDetachForMergeClearsVerificationAndSocial(t *testing.T) {
	fake := newFakeCasdoor(t)
	fake.users["wechat_temp"] = casdoorsdk.User{
		Owner:      "built-in",
		Name:       "wechat_temp",
		Id:         "uid-temp",
		Tag:        VerifiedTag,
		IsVerified: true,
		WeChat:     "openid-temp",
		QQ:         "qq-temp",
		Properties: map[string]string{
			"student_id":          "2026000001",
			"current_student_id":  "2026000001",
			"verified_by":         VerifiedBySchoolAuth,
			"uid":                 "uid-temp",
			"has_custom_password": "true",
		},
	}

	if err := fake.provider().DetachForMerge(context.Background(), "wechat_temp"); err != nil {
		t.Fatalf("撤销临时账号状态失败: %v", err)
	}
	_, updated, columns := fake.snapshot()
	if len(updated) != 1 {
		t.Fatalf("应回写 1 次，实际 %d", len(updated))
	}
	if columns[0] != "tag,isVerified,properties,wechat,qq" {
		t.Fatalf("回写列集合错误: %q", columns[0])
	}
	got := updated[0]
	if got.Tag != "" || got.IsVerified || got.WeChat != "" || got.QQ != "" {
		t.Fatalf("核验标记与社交绑定应清空: %+v", got)
	}
	for _, key := range []string{"student_id", "current_student_id", "verified_by", "uid"} {
		if _, exists := got.Properties[key]; exists {
			t.Fatalf("学号属性 %s 应清除: %+v", key, got.Properties)
		}
	}
	if got.Properties["has_custom_password"] != "true" {
		t.Fatalf("无关属性应保留: %+v", got.Properties)
	}
}

// 把微信、QQ 绑定写到目标账号，只更新非空项。
func TestAttachSocialWritesSelectedColumns(t *testing.T) {
	fake := newFakeCasdoor(t)
	fake.users["target_user"] = casdoorsdk.User{
		Owner: "built-in",
		Name:  "target_user",
		Id:    "uid-target",
	}

	if err := fake.provider().AttachSocial(context.Background(), "target_user", "openid-new", ""); err != nil {
		t.Fatalf("写入社交绑定失败: %v", err)
	}
	_, updated, columns := fake.snapshot()
	if len(updated) != 1 || columns[0] != "wechat" {
		t.Fatalf("应只更新 wechat 列: %v %q", len(updated), columns)
	}
	if updated[0].WeChat != "openid-new" || updated[0].QQ != "" {
		t.Fatalf("写入内容错误: %+v", updated[0])
	}

	if err := fake.provider().AttachSocial(context.Background(), "target_user", "", ""); err != nil {
		t.Fatalf("空值应幂等: %v", err)
	}
	if _, updated, _ := fake.snapshot(); len(updated) != 1 {
		t.Fatalf("空值不应触发回写: %d", len(updated))
	}
}

// 删除账号：存在时调用 delete-user，不存在视为已清理。
func TestDeleteAccountHandlesExistingAndMissing(t *testing.T) {
	fake := newFakeCasdoor(t)
	fake.users["temp_user"] = casdoorsdk.User{Owner: "built-in", Name: "temp_user"}

	if err := fake.provider().DeleteAccount(context.Background(), "temp_user"); err != nil {
		t.Fatalf("删除账号失败: %v", err)
	}
	fake.mu.Lock()
	deleted := append([]string(nil), fake.deleted...)
	_, stillExists := fake.users["temp_user"]
	fake.mu.Unlock()
	if len(deleted) != 1 || deleted[0] != "temp_user" || stillExists {
		t.Fatalf("账号应被删除: %v %v", deleted, stillExists)
	}

	if err := fake.provider().DeleteAccount(context.Background(), "missing_user"); err != nil {
		t.Fatalf("账号不存在应视为成功: %v", err)
	}
}

// 升学换学号：current_student_id 与 student_id 切到新学号，旧学号进入历史。
func TestRecordStudentUpgradeUpdatesProperties(t *testing.T) {
	fake := newFakeCasdoor(t)
	fake.users["2026000001"] = casdoorsdk.User{
		Owner: "built-in",
		Name:  "2026000001",
		Id:    "uid-1",
		Properties: map[string]string{
			"student_id":          "2026000001",
			"current_student_id":  "2026000001",
			"has_custom_password": "true",
		},
	}

	if err := fake.provider().RecordStudentUpgrade(context.Background(), "2026000001", "M2026000002", "2026000001"); err != nil {
		t.Fatalf("同步升学属性失败: %v", err)
	}
	_, updated, columns := fake.snapshot()
	if len(updated) != 1 || columns[0] != "properties" {
		t.Fatalf("应只更新 properties 列: %v %q", len(updated), columns)
	}
	got := updated[0].Properties
	if got["current_student_id"] != "M2026000002" || got["student_id"] != "M2026000002" {
		t.Fatalf("主学号未切换: %+v", got)
	}
	if got["history_student_ids"] != "2026000001" {
		t.Fatalf("历史学号未记录: %+v", got)
	}
	if got["uid"] != "uid-1" || got["has_custom_password"] != "true" {
		t.Fatalf("其他属性应保留: %+v", got)
	}
}

// 验签用户中心官方 access_token：接受 RS256、iss 一致且未过期的令牌；
// 其余算法、签发者、有效期与令牌类型的异常一律拒绝。
func TestVerifyUserCenterToken(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("生成测试 RSA 密钥失败: %v", err)
	}
	pubDER, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		t.Fatalf("编码测试公钥失败: %v", err)
	}
	pubPEM := pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: pubDER})
	provider := &CasdoorProvider{
		certificate: string(pubPEM),
		endpoint:    "https://auth2.njust.store",
	}

	baseClaims := func() jwt.MapClaims {
		now := time.Now()
		return jwt.MapClaims{
			"id":   "uid-wechat_abc",
			"name": "wechat_abc",
			"iss":  "https://auth2.njust.store",
			"sub":  "uid-wechat_abc",
			"iat":  now.Unix(),
			"nbf":  now.Add(-time.Minute).Unix(),
			"exp":  now.Add(time.Hour).Unix(),
		}
	}
	sign := func(method jwt.SigningMethod, keyObj any, claims jwt.MapClaims) string {
		t.Helper()
		signed, signErr := jwt.NewWithClaims(method, claims).SignedString(keyObj)
		if signErr != nil {
			t.Fatalf("签发测试令牌失败: %v", signErr)
		}
		return signed
	}

	valid := sign(jwt.SigningMethodRS256, key, baseClaims())
	account, err := provider.VerifyUserCenterToken(context.Background(), valid)
	if err != nil {
		t.Fatalf("合法令牌应通过校验: %v", err)
	}
	if account.ID != "uid-wechat_abc" || account.Name != "wechat_abc" {
		t.Fatalf("解析出的账号错误: %+v", account)
	}

	// iss 末尾带斜杠按同一签发者处理。
	trailing := baseClaims()
	trailing["iss"] = "https://auth2.njust.store/"
	if _, err := provider.VerifyUserCenterToken(context.Background(), sign(jwt.SigningMethodRS256, key, trailing)); err != nil {
		t.Fatalf("带尾斜杠的 iss 应通过: %v", err)
	}

	cases := map[string]string{}
	wrongIssuer := baseClaims()
	wrongIssuer["iss"] = "https://evil.example.com"
	cases["签发者不匹配"] = sign(jwt.SigningMethodRS256, key, wrongIssuer)

	expired := baseClaims()
	expired["exp"] = time.Now().Add(-time.Hour).Unix()
	expired["iat"] = time.Now().Add(-2 * time.Hour).Unix()
	expired["nbf"] = time.Now().Add(-2 * time.Hour).Unix()
	cases["已过期"] = sign(jwt.SigningMethodRS256, key, expired)

	missingExp := baseClaims()
	delete(missingExp, "exp")
	cases["缺少 exp"] = sign(jwt.SigningMethodRS256, key, missingExp)

	missingID := baseClaims()
	delete(missingID, "id")
	cases["缺少账号 Id"] = sign(jwt.SigningMethodRS256, key, missingID)

	refresh := baseClaims()
	refresh["tokenType"] = "refresh-token"
	cases["刷新令牌"] = sign(jwt.SigningMethodRS256, key, refresh)

	cases["非 RS256 算法"] = sign(jwt.SigningMethodRS512, key, baseClaims())
	cases["HS256 算法"] = sign(jwt.SigningMethodHS256, []byte("shared-secret"), baseClaims())

	tampered := valid[:len(valid)-2] + "aa"
	if tampered == valid {
		tampered = valid[:len(valid)-2] + "bb"
	}
	cases["签名被篡改"] = tampered

	for name, token := range cases {
		if _, err := provider.VerifyUserCenterToken(context.Background(), token); err == nil {
			t.Fatalf("%s 的令牌应被拒绝", name)
		} else if errors.Is(err, nil) {
			t.Fatalf("%s 的错误不应为空", name)
		}
	}
}
