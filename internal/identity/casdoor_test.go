package identity

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/casdoor/casdoor-go-sdk/casdoorsdk"
)

// fakeCasdoor 模拟账号中心的管理接口，只实现被测方法用到的三个动作。
type fakeCasdoor struct {
	mu      sync.Mutex
	users   map[string]casdoorsdk.User
	added   []casdoorsdk.User
	updated []casdoorsdk.User
	columns []string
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
