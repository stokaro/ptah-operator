package runner

import (
	"context"
	"testing"
)

// postgresBounds and mysqlBounds are the parameters the runner adds, in the
// order it adds them.
const (
	postgresBounds = "tcp_keepalives_idle=60&tcp_keepalives_interval=10&tcp_keepalives_count=6" +
		"&tcp_user_timeout=120000&client_connection_check_interval=10000"
	mysqlBounds = "wait_timeout=300"
)

// The bounds go after everything the URL says, and the URL is kept byte for
// byte ahead of them: the login, an escaped password and the parameters the
// user wrote reach the driver as written.
func TestBoundedDatabaseURLAddsTheBoundsOfItsEngine(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		url  string
		want string
	}{
		{
			name: "PostgreSQL without a query",
			url:  "postgres://app:p%40ss@db.example:5432/app",
			want: "postgres://app:p%40ss@db.example:5432/app?" + postgresBounds,
		},
		{
			name: "PostgreSQL with a query",
			url:  "postgresql://app:secret@db.example/app?sslmode=require&application_name=ptah",
			want: "postgresql://app:secret@db.example/app?sslmode=require&application_name=ptah&" + postgresBounds,
		},
		{
			name: "PostgreSQL with an empty query",
			url:  "postgres://app@db.example/app?",
			want: "postgres://app@db.example/app?" + postgresBounds,
		},
		{
			name: "PostgreSQL with a query that ends in a separator",
			url:  "postgres://app@db.example/app?sslmode=disable&",
			want: "postgres://app@db.example/app?sslmode=disable&" + postgresBounds,
		},
		{
			name: "PostgreSQL with a fragment",
			url:  "postgres://app@db.example/app?sslmode=disable#primary",
			want: "postgres://app@db.example/app?sslmode=disable&" + postgresBounds + "#primary",
		},
		{
			name: "MySQL URL",
			url:  "mysql://app:secret@db.example:3306/app",
			want: "mysql://app:secret@db.example:3306/app?" + mysqlBounds,
		},
		{
			name: "MariaDB URL with a query",
			url:  "mariadb://app:secret@db.example/app?tls=true",
			want: "mariadb://app:secret@db.example/app?tls=true&" + mysqlBounds,
		},
		{
			name: "MySQL network DSN",
			url:  "app:s?cret@tcp(db.example:3306)/app",
			want: "app:s?cret@tcp(db.example:3306)/app?" + mysqlBounds,
		},
		{
			name: "MySQL network DSN with a query",
			url:  "mysql://app:secret@tcp(db.example:3306)/app?parseTime=true",
			want: "mysql://app:secret@tcp(db.example:3306)/app?parseTime=true&" + mysqlBounds,
		},
		{
			name: "MySQL network DSN with an empty query",
			url:  "app:secret@unix(/run/mysqld/mysqld.sock)/app?",
			want: "app:secret@unix(/run/mysqld/mysqld.sock)/app?" + mysqlBounds,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			got, err := boundedDatabaseURL(row.url)
			if err != nil {
				t.Fatalf("boundedDatabaseURL(%q) error = %v", row.url, err)
			}
			if got != row.want {
				t.Fatalf("boundedDatabaseURL(%q)\n got %q\nwant %q", row.url, got, row.want)
			}
		})
	}
}

// A setting the URL already makes is left as the URL makes it, however the
// server would read it: a query key in another letter case, or a switch in
// the options parameter, which the server applies before its startup
// parameters and which a bound sent beside it would overrule.
func TestBoundedDatabaseURLLeavesWhatTheURLSets(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		url  string
		want string
	}{
		{
			name: "every bound in the query",
			url: "postgres://app@db.example/app?tcp_keepalives_idle=1&tcp_keepalives_interval=2" +
				"&tcp_keepalives_count=3&tcp_user_timeout=0&client_connection_check_interval=0",
			want: "postgres://app@db.example/app?tcp_keepalives_idle=1&tcp_keepalives_interval=2" +
				"&tcp_keepalives_count=3&tcp_user_timeout=0&client_connection_check_interval=0",
		},
		{
			name: "a key in upper case",
			url:  "postgres://app@db.example/app?TCP_USER_TIMEOUT=0",
			want: "postgres://app@db.example/app?TCP_USER_TIMEOUT=0&tcp_keepalives_idle=60&tcp_keepalives_interval=10" +
				"&tcp_keepalives_count=6&client_connection_check_interval=10000",
		},
		{
			name: "an escaped key",
			url:  "postgres://app@db.example/app?tcp%5Fuser%5Ftimeout=0",
			want: "postgres://app@db.example/app?tcp%5Fuser%5Ftimeout=0&tcp_keepalives_idle=60&tcp_keepalives_interval=10" +
				"&tcp_keepalives_count=6&client_connection_check_interval=10000",
		},
		{
			name: "a -c switch with a space",
			url:  "postgres://app@db.example/app?options=-c%20tcp_keepalives_idle%3D5",
			want: "postgres://app@db.example/app?options=-c%20tcp_keepalives_idle%3D5&tcp_keepalives_interval=10" +
				"&tcp_keepalives_count=6&tcp_user_timeout=120000&client_connection_check_interval=10000",
		},
		{
			name: "a joined -c switch with dashes",
			url:  "postgres://app@db.example/app?options=-ctcp-keepalives-count%3D2",
			want: "postgres://app@db.example/app?options=-ctcp-keepalives-count%3D2&tcp_keepalives_idle=60" +
				"&tcp_keepalives_interval=10&tcp_user_timeout=120000&client_connection_check_interval=10000",
		},
		{
			name: "options ending in a backslash the server drops",
			url:  "postgres://app@db.example/app?options=-c%20tcp_user_timeout%3D0%20%5C",
			want: "postgres://app@db.example/app?options=-c%20tcp_user_timeout%3D0%20%5C&tcp_keepalives_idle=60" +
				"&tcp_keepalives_interval=10&tcp_keepalives_count=6&client_connection_check_interval=10000",
		},
		{
			name: "a long switch among others",
			url:  "postgres://app@db.example/app?options=-c%20search_path%3Dapp%20--client_connection_check_interval%3D0",
			want: "postgres://app@db.example/app?options=-c%20search_path%3Dapp%20--client_connection_check_interval%3D0&" +
				"tcp_keepalives_idle=60&tcp_keepalives_interval=10&tcp_keepalives_count=6&tcp_user_timeout=120000",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			got, err := boundedDatabaseURL(row.url)
			if err != nil {
				t.Fatalf("boundedDatabaseURL(%q) error = %v", row.url, err)
			}
			if got != row.want {
				t.Fatalf("boundedDatabaseURL(%q)\n got %q\nwant %q", row.url, got, row.want)
			}
		})
	}
}

func TestBoundedDatabaseURLRefusesWhatItCannotBound(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		url     string
		refusal string
	}{
		{name: "another engine", url: "sqlserver://app@db.example/app", refusal: "database URL uses an unsupported scheme"},
		{name: "no scheme", url: "db.example/app", refusal: "database URL is invalid"},
		{name: "an invalid query", url: "postgres://app@db.example/app?a=%zz", refusal: "database URL has an invalid query"},
		{name: "a DSN without a database", url: "app@tcp(db.example:3306)/", refusal: "MySQL network DSN has an invalid database name"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			got, err := boundedDatabaseURL(row.url)
			if err == nil || err.Error() != row.refusal {
				t.Fatalf("boundedDatabaseURL(%q) = %q, %v, want the refusal %q", row.url, got, err, row.refusal)
			}
			if got != "" {
				t.Fatalf("boundedDatabaseURL(%q) refused and returned %q", row.url, got)
			}
		})
	}
}

// Every child a read starts receives the bounded URL, and the target the run
// reports, and the binding it is checked against, are those of the URL as the
// user wrote it. A binding computed from the bounded URL would name another
// execution context, and the read would refuse its own target before starting
// a child. The scripted documents are PostgreSQL's, so a MySQL read fails
// after its first child, which is all this row reads.
func TestEveryChildOfARunReceivesTheBoundedURL(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		url    string
		engine string
		want   string
	}{
		{
			name:   "PostgreSQL",
			url:    "postgres://app:secret@db.example/app?sslmode=require",
			engine: "PostgreSQL",
			want:   "postgres://app:secret@db.example/app?sslmode=require&" + postgresBounds,
		},
		{
			name:   "MySQL",
			url:    "mysql://app:secret@tcp(db.example:3306)/app",
			engine: "MySQL",
			want:   "mysql://app:secret@tcp(db.example:3306)/app?" + mysqlBounds,
		},
	} {
		for _, operation := range []Operation{OperationObserve, OperationPlan} {
			t.Run(row.name+"/"+string(operation), func(t *testing.T) {
				t.Parallel()
				digest, err := TargetIdentityDigest(row.url)
				if err != nil {
					t.Fatal(err)
				}
				environment := environmentFor(boundReadEnvironment("bounded-"+string(operation), row.url, digest), row.url, row.engine)
				executor := &scriptedExecutor{t: t, responses: childReads(t, operation)}
				result := Run(context.Background(), Config{Operation: operation, Environment: environment, Executor: executor})
				if len(executor.calls) == 0 {
					t.Fatalf("the read started no child: error=%#v", result.Error)
				}
				if result.TargetIdentityDigest != digest {
					t.Fatalf("the run reports target %q, want %q, the identity of the URL as written", result.TargetIdentityDigest, digest)
				}
				for index, call := range executor.calls {
					if got := environmentMap(call.Env)[EnvDatabaseURL]; got != row.want {
						t.Fatalf("child %d (%v) received %s=%q, want %q", index, call.Args, EnvDatabaseURL, got, row.want)
					}
				}
			})
		}
	}
}
