package httpapi

import "testing"

func TestTicketInputResolveFromRawURL(t *testing.T) {
	cases := []struct {
		name        string
		raw         string
		wantTicket  string
		wantService string
	}{
		{
			name:        "仅含 ticket",
			raw:         "https://bkjw.njust.edu.cn/index?ticket=ST-123",
			wantTicket:  "ST-123",
			wantService: "https://bkjw.njust.edu.cn/index",
		},
		{
			name:        "保留其它参数",
			raw:         "https://bkjw.njust.edu.cn/index?x=1&ticket=ST-123&y=2",
			wantTicket:  "ST-123",
			wantService: "https://bkjw.njust.edu.cn/index?x=1&y=2",
		},
		{
			name:        "ticket 位于末尾",
			raw:         "https://ehall2.njust.edu.cn/a/b?x=1&ticket=ST-9",
			wantTicket:  "ST-9",
			wantService: "https://ehall2.njust.edu.cn/a/b?x=1",
		},
		{
			name:        "保留原有编码",
			raw:         "https://ehall2.njust.edu.cn/a?q=%E4%B8%AD&ticket=ST-7",
			wantTicket:  "ST-7",
			wantService: "https://ehall2.njust.edu.cn/a?q=%E4%B8%AD",
		},
		{
			name:        "丢弃片段",
			raw:         "https://bkjw.njust.edu.cn/index?ticket=ST-5#frag",
			wantTicket:  "ST-5",
			wantService: "https://bkjw.njust.edu.cn/index",
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			ticket, service, err := (ticketInput{RawURL: testCase.raw}).resolve()
			if err != nil {
				t.Fatalf("解析失败: %v", err)
			}
			if ticket != testCase.wantTicket {
				t.Fatalf("ticket 错误: 期望 %q，实际 %q", testCase.wantTicket, ticket)
			}
			if service != testCase.wantService {
				t.Fatalf("service 错误: 期望 %q，实际 %q", testCase.wantService, service)
			}
		})
	}
}

func TestTicketInputResolveFromAliasField(t *testing.T) {
	ticket, service, err := (ticketInput{RawURLAlias: "https://bkjw.njust.edu.cn/index?ticket=ST-abc"}).resolve()
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	if ticket != "ST-abc" || service != "https://bkjw.njust.edu.cn/index" {
		t.Fatalf("解析结果错误: %q %q", ticket, service)
	}
}

func TestTicketInputResolveFromExplicitFields(t *testing.T) {
	ticket, service, err := (ticketInput{
		Ticket:  "ST-123",
		Service: "https://bkjw.njust.edu.cn/index",
	}).resolve()
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	if ticket != "ST-123" || service != "https://bkjw.njust.edu.cn/index" {
		t.Fatalf("解析结果错误: %q %q", ticket, service)
	}
}

func TestTicketInputResolveAcceptsConsistentExtraFields(t *testing.T) {
	ticket, service, err := (ticketInput{
		RawURL:  "https://bkjw.njust.edu.cn/index?ticket=ST-123",
		Ticket:  "ST-123",
		Service: "https://bkjw.njust.edu.cn/index/",
	}).resolve()
	if err != nil {
		t.Fatalf("一致的回跳地址应当通过: %v", err)
	}
	if ticket != "ST-123" || service != "https://bkjw.njust.edu.cn/index" {
		t.Fatalf("解析结果错误: %q %q", ticket, service)
	}
}

func TestTicketInputResolveRejectsInvalidInput(t *testing.T) {
	cases := []struct {
		name  string
		input ticketInput
	}{
		{name: "缺少全部字段", input: ticketInput{}},
		{name: "缺少 service", input: ticketInput{Ticket: "ST-1"}},
		{name: "缺少 ticket", input: ticketInput{Service: "https://bkjw.njust.edu.cn/index"}},
		{name: "回跳地址缺少 ticket", input: ticketInput{RawURL: "https://bkjw.njust.edu.cn/index"}},
		{name: "协议不允许", input: ticketInput{RawURL: "ftp://bkjw.njust.edu.cn/index?ticket=ST-1"}},
		{name: "缺少主机名", input: ticketInput{RawURL: "https:///index?ticket=ST-1"}},
		{name: "包含用户信息", input: ticketInput{RawURL: "https://user:pass@bkjw.njust.edu.cn/index?ticket=ST-1"}},
		{
			name:  "ticket 不一致",
			input: ticketInput{RawURL: "https://bkjw.njust.edu.cn/index?ticket=ST-1", Ticket: "ST-2"},
		},
		{
			name:  "service 不一致",
			input: ticketInput{RawURL: "https://bkjw.njust.edu.cn/index?ticket=ST-1", Service: "https://evil.example.com/index"},
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			if _, _, err := testCase.input.resolve(); err == nil {
				t.Fatal("非法入参应当返回错误")
			}
		})
	}
}
