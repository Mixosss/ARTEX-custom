package db

import (
	"database/sql"
	"regexp"
	"strings"
	"testing"
)

type interceptRuleExecFunc func(string, ...any) (sql.Result, error)

func (f interceptRuleExecFunc) Exec(query string, args ...any) (sql.Result, error) {
	return f(query, args...)
}

func TestDeleteEndpointPatternRequiresURLPathAuthority(t *testing.T) {
	re := regexp.MustCompile(deleteEndpointPathPattern)
	for _, input := range []string{
		`{"command":"cat /var/delete/status"}`,
		`{"command":"grep -R 'remove' /etc/app"}`,
		`{"command":"python -c 'open(\"/tmp/delete.log\").read()'"}`,
		`{"command":"curl http://t.com/api/delivery"}`,
		`{"command":"curl 'http://t.com?next=/delete'"}`,
		`{"command":"curl 'http://t.com#fragment=/delete'"}`,
		`{"command":"curl file:///tmp/delete/status"}`,
	} {
		if re.MatchString(input) {
			t.Errorf("ordinary file path or safe URL was matched: %s", input)
		}
	}
	for _, input := range []string{
		`{"command":"curl 'http://t.com/api/user/delete?id=1'"}`,
		`{"command":"curl -X POST http://t.com/admin/delete -d id=1"}`,
		`{"url":"https://t.com/v1/user/remove/4"}`,
	} {
		if !re.MatchString(input) {
			t.Errorf("deletion endpoint was not matched: %s", input)
		}
	}
}

func TestUpgradeDeleteEndpointRuleUpdatesOnlyLegacySeed(t *testing.T) {
	called := false
	err := (&DB{}).seedDefaultInterceptRulesV4WithExec(interceptRuleExecFunc(func(query string, args ...any) (sql.Result, error) {
		called = true
		if !strings.Contains(query, "AND pattern=$3") {
			t.Fatalf("upgrade does not restrict update to the legacy pattern: %s", query)
		}
		if len(args) != 3 || args[0] != deleteEndpointPathPattern || args[1] != "[内置] 删除类接口路径" || args[2] != legacyDeleteEndpointPathPatternV3 {
			t.Fatalf("unexpected upgrade args: %#v", args)
		}
		if strings.Contains(query, "enabled=") {
			t.Fatalf("upgrade must preserve the rule's enabled state: %s", query)
		}
		return nil, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	if !called {
		t.Fatal("upgrade did not attempt to update the legacy seed")
	}
}
