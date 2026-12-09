package dnsfront

import "testing"

func TestQueryLogByClient(t *testing.T) {
	l := newQueryLog()
	web, db := "web", "db"
	for i, c := range []*string{&web, nil, &db, &web, &web} {
		l.add(LogEntry{Client: c, Domain: string(rune('a' + i))})
	}
	got := l.byClient("web", 2)
	if len(got) != 2 || got[0].Domain != "e" || got[1].Domain != "d" {
		t.Fatalf("byClient = %+v", got)
	}
	if len(l.byClient("nobody", 10)) != 0 {
		t.Fatal("不存在的容器应为空")
	}
}

func TestQueryLogTopDomains(t *testing.T) {
	l := newQueryLog()
	for _, d := range []string{"a.com", "b.com", "a.com", "c.com", "a.com", "b.com"} {
		l.add(LogEntry{Domain: d, Time: 100})
	}
	l.add(LogEntry{Domain: "old.com", Time: 1})
	got := l.topDomains(50, 2)
	if len(got) != 2 || got[0] != (DomainCount{"a.com", 3}) || got[1] != (DomainCount{"b.com", 2}) {
		t.Fatalf("top = %+v", got)
	}
}
