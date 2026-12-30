package graphql_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	graphql "github.com/graph-gophers/graphql-go"
	qerrors "github.com/graph-gophers/graphql-go/errors"
	"github.com/graph-gophers/graphql-go/gqltesting"
	"github.com/graph-gophers/graphql-go/log"
)

type rootResolver struct {
	*helloResolver
	*helloSaidResolver
	*helloSaidNullableResolver
}

type helloResolver struct{}

func (r *helloResolver) Hello() string {
	return "Hello world!"
}

var (
	errResolver      = errors.New("resolver error")
	resolverQueryErr = &qerrors.QueryError{Message: "query", ResolverError: errResolver}
)

type helloSaidResolver struct {
	err      error
	upstream <-chan *helloSaidEventResolver
}

type helloSaidEventResolver struct {
	msg string
	err error
}

func (r *helloSaidResolver) HelloSaid(ctx context.Context) (chan *helloSaidEventResolver, error) {
	if r.err != nil {
		return nil, r.err
	}

	c := make(chan *helloSaidEventResolver)
	go func() {
		for r := range r.upstream {
			select {
			case <-ctx.Done():
				close(c)
				return
			case c <- r:
			}
		}
		close(c)
	}()

	return c, nil
}

func (r *rootResolver) OtherField(ctx context.Context) <-chan int32 {
	return make(chan int32)
}

func (r *helloSaidEventResolver) Msg() (string, error) {
	return r.msg, r.err
}

func closedUpstream(rr ...*helloSaidEventResolver) <-chan *helloSaidEventResolver {
	c := make(chan *helloSaidEventResolver, len(rr))
	for _, r := range rr {
		c <- r
	}
	close(c)
	return c
}

type helloSaidNullableResolver struct {
	err      error
	upstream <-chan *helloSaidNullableEventResolver
}

type helloSaidNullableEventResolver struct {
	msg *string
	err error
}

func (r *helloSaidNullableResolver) HelloSaidNullable(ctx context.Context) (chan *helloSaidNullableEventResolver, error) {
	if r.err != nil {
		return nil, r.err
	}

	c := make(chan *helloSaidNullableEventResolver)
	go func() {
		for r := range r.upstream {
			select {
			case <-ctx.Done():
				close(c)
				return
			case c <- r:
			}
		}
		close(c)
	}()

	return c, nil
}

func (r *helloSaidNullableEventResolver) Msg() (*string, error) {
	return r.msg, r.err
}

func closedUpstreamNullable(rr ...*helloSaidNullableEventResolver) <-chan *helloSaidNullableEventResolver {
	c := make(chan *helloSaidNullableEventResolver, len(rr))
	for _, r := range rr {
		c <- r
	}
	close(c)
	return c
}

type variableLimitSubscriptionResolver struct {
	called atomic.Bool
}

func (*variableLimitSubscriptionResolver) Hello() string { return "hello" }

func (r *variableLimitSubscriptionResolver) Values(args struct{ Input *[]string }) <-chan string {
	r.called.Store(true)
	ch := make(chan string)
	close(ch)
	return ch
}

func TestSubscriptionVariableValidationErrorLimit(t *testing.T) {
	const maxErrors = 20
	resolver := &variableLimitSubscriptionResolver{}
	schema := graphql.MustParseSchema(`
		type Query { hello: String! }
		type Subscription { values(input: [String!]): String! }
	`, resolver)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	responses, err := schema.Subscribe(ctx,
		`subscription ($input: [String!]) { values(input: $input) }`,
		"", map[string]any{"input": make([]any, 100)})
	if err != nil {
		t.Fatal(err)
	}

	select {
	case value, ok := <-responses:
		if !ok {
			t.Fatal("subscription closed without a validation response")
		}
		response, ok := value.(*graphql.Response)
		if !ok {
			t.Fatalf("unexpected subscription response type %T", value)
		}
		if len(response.Errors) != maxErrors+1 {
			t.Fatalf("expected %d validation errors including the limit error, got %d", maxErrors+1, len(response.Errors))
		}
		if response.Errors[maxErrors].Rule != "MaxVariableValidationErrors" {
			t.Errorf("expected final error rule MaxVariableValidationErrors, got %q", response.Errors[maxErrors].Rule)
		}
	case <-ctx.Done():
		t.Fatal("timed out waiting for the validation response")
	}

	select {
	case _, ok := <-responses:
		if ok {
			t.Error("expected subscription channel to close after the validation response")
		}
	case <-ctx.Done():
		t.Fatal("timed out waiting for the subscription channel to close")
	}
	if resolver.called.Load() {
		t.Error("subscription resolver was called for invalid variables")
	}
}

func TestSchemaSubscribe(t *testing.T) {
	gqltesting.RunSubscribes(t, []*gqltesting.TestSubscription{
		{
			Name: "ok",
			Schema: graphql.MustParseSchema(schema, &rootResolver{
				helloSaidResolver: &helloSaidResolver{
					upstream: closedUpstream(
						&helloSaidEventResolver{msg: "Hello world!"},
						&helloSaidEventResolver{err: errResolver},
						&helloSaidEventResolver{msg: "Hello again!"},
					),
				},
			}),
			Query: `
				subscription onHelloSaid {
					helloSaid {
						msg
					}
				}
			`,
			ExpectedResults: []gqltesting.TestResponse{
				{
					Data: json.RawMessage(`
						{
							"helloSaid": {
								"msg": "Hello world!"
							}
						}
					`),
				},
				{
					Data: json.RawMessage(`
						null
					`),
					Errors: []*qerrors.QueryError{qerrors.Errorf("%s", errResolver)},
				},
				{
					Data: json.RawMessage(`
						{
							"helloSaid": {
								"msg": "Hello again!"
							}
						}
					`),
				},
			},
		},
		{
			Name:   "parse_errors",
			Schema: graphql.MustParseSchema(schema, &rootResolver{}),
			Query:  `invalid graphQL query`,
			ExpectedResults: []gqltesting.TestResponse{
				{
					Errors: []*qerrors.QueryError{qerrors.Errorf("%s", `syntax error: unexpected "invalid", expecting "fragment" (line 1, column 9)`)},
				},
			},
		},
		{
			Name:   "subscribe_to_query_succeeds",
			Schema: graphql.MustParseSchema(schema, &rootResolver{}),
			Query: `
				query Hello {
					hello
				}
			`,
			ExpectedResults: []gqltesting.TestResponse{
				{
					Data: json.RawMessage(`
						{
							"hello": "Hello world!"
						}
					`),
				},
			},
		},
		{
			Name: "subscription_resolver_can_error",
			Schema: graphql.MustParseSchema(schema, &rootResolver{
				helloSaidResolver: &helloSaidResolver{err: errResolver},
			}),
			Query: `
				subscription onHelloSaid {
					helloSaid {
						msg
					}
				}
			`,
			ExpectedResults: []gqltesting.TestResponse{
				{
					Data: json.RawMessage(`
						null
					`),
					Errors: []*qerrors.QueryError{qerrors.Errorf("%s", errResolver)},
				},
			},
		},
		{
			Name: "subscription_resolver_can_error_optional_msg",
			Schema: graphql.MustParseSchema(schema, &rootResolver{
				helloSaidNullableResolver: &helloSaidNullableResolver{
					upstream: closedUpstreamNullable(
						&helloSaidNullableEventResolver{err: errResolver},
					),
				},
			}),
			Query: `
				subscription onHelloSaid {
					helloSaidNullable {
						msg
					}
				}
			`,
			ExpectedResults: []gqltesting.TestResponse{
				{
					Data: json.RawMessage(`
						{
							"helloSaidNullable": {
								"msg": null
							}
						}
					`),
					Errors: []*qerrors.QueryError{qerrors.Errorf("%s", errResolver)},
				},
			},
		},
		{
			Name: "subscription_resolver_can_error_optional_event",
			Schema: graphql.MustParseSchema(schema, &rootResolver{
				helloSaidNullableResolver: &helloSaidNullableResolver{err: errResolver},
			}),
			Query: `
				subscription onHelloSaid {
					helloSaidNullable {
						msg
					}
				}
			`,
			ExpectedResults: []gqltesting.TestResponse{
				{
					Data: json.RawMessage(`
						{
							"helloSaidNullable": null
						}
					`),
					Errors: []*qerrors.QueryError{qerrors.Errorf("%s", errResolver)},
				},
			},
		},
		{
			Name: "subscription_resolver_can_query_error",
			Schema: graphql.MustParseSchema(schema, &rootResolver{
				helloSaidResolver: &helloSaidResolver{err: resolverQueryErr},
			}),
			Query: `
				subscription onHelloSaid {
					helloSaid {
						msg
					}
				}
			`,
			ExpectedResults: []gqltesting.TestResponse{
				{
					Data: json.RawMessage(`
						null
					`),
					Errors: []*qerrors.QueryError{resolverQueryErr},
				},
			},
		},
		{
			Name:   "schema_without_resolver_errors",
			Schema: graphql.MustParseSchema(schema, nil),
			Query: `
				subscription onHelloSaid {
					helloSaid {
						msg
					}
				}
			`,
			ExpectedErr: errors.New("schema created without resolver, can not subscribe"),
		},
	})
}

func TestRootOperations_invalidSubscriptionSchema(t *testing.T) {
	type args struct {
		Schema string
	}
	type want struct {
		Error string
	}
	testTable := map[string]struct {
		Args args
		Want want
	}{
		"Subscription as incorrect type": {
			Args: args{
				Schema: `
					schema {
						query: Query
						subscription: String
					}
					type Query {
						thing: String
					}
				`,
			},
			Want: want{Error: `root operation "subscription" must be an OBJECT`},
		},
		"Subscription declared by schema, but type not present": {
			Args: args{
				Schema: `
					schema {
						query: Query
						subscription: Subscription
					}
					type Query {
						hello: String!
					}
				`,
			},
			Want: want{Error: `graphql: type "Subscription" not found`},
		},
	}

	for name, tt := range testTable {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, err := graphql.ParseSchema(tt.Args.Schema, nil)
			if err == nil || err.Error() != tt.Want.Error {
				t.Logf("got:  %v", err)
				t.Logf("want: %s", tt.Want.Error)
				t.Fail()
			}
		})
	}
}

func TestRootOperations_validSubscriptionSchema(t *testing.T) {
	gqltesting.RunSubscribes(t, []*gqltesting.TestSubscription{
		{
			Name: "Default name, schema omitted",
			Schema: graphql.MustParseSchema(`
				type Query {
					hello: String!
				}
				type Subscription {
					helloSaid: HelloSaidEvent!
				}
				type HelloSaidEvent {
					msg: String!
				}
			`, &rootResolver{helloSaidResolver: &helloSaidResolver{upstream: closedUpstream(&helloSaidEventResolver{msg: "Hello world!"})}}),
			Query: `subscription { helloSaid { msg } }`,
			ExpectedResults: []gqltesting.TestResponse{
				{
					Data: json.RawMessage(`{"helloSaid": {"msg": "Hello world!"}}`),
				},
			},
		},
		{
			Name: "Custom name, schema omitted",
			Schema: graphql.MustParseSchema(`
				type Query {
					hello: String!
				}
				type SubscriptionType {
					helloSaid: HelloSaidEvent!
				}
				type HelloSaidEvent {
					msg: String!
				}
			`, &rootResolver{}),
			Query:       `subscription { helloSaid { msg } }`,
			ExpectedErr: errors.New("no subscriptions are offered by the schema"),
		},
		{
			Name: "Custom name, schema required",
			Schema: graphql.MustParseSchema(`
					schema {
						query: Query
						subscription: SubscriptionType
					}
					type Query {
						hello: String!
					}
					type SubscriptionType {
						helloSaid: HelloSaidEvent!
					}
					type HelloSaidEvent {
						msg: String!
					}
			`, &rootResolver{helloSaidResolver: &helloSaidResolver{upstream: closedUpstream(&helloSaidEventResolver{msg: "Hello world!"})}}),
			Query: `subscription { helloSaid { msg } }`,
			ExpectedResults: []gqltesting.TestResponse{
				{
					Data: json.RawMessage(`{"helloSaid": {"msg": "Hello world!"}}`),
				},
			},
		},
		{
			Name: "Explicit schema without subscription field",
			Schema: graphql.MustParseSchema(`
					schema {
						query: Query
					}
					type Query {
						hello: String!
					}
					type Subscription {
						helloSaid: HelloSaidEvent!
					}
					type HelloSaidEvent {
						msg: String!
					}
			`, &rootResolver{helloSaidResolver: &helloSaidResolver{upstream: closedUpstream(&helloSaidEventResolver{msg: "Hello world!"})}}),
			Query:       `subscription { helloSaid { msg } }`,
			ExpectedErr: errors.New("no subscriptions are offered by the schema"),
		},
	})
}

func TestError_multiple_subscription_fields(t *testing.T) {
	gqltesting.RunSubscribes(t, []*gqltesting.TestSubscription{
		{
			Name: "Explicit schema without subscription field",
			Schema: graphql.MustParseSchema(`
					schema {
						query: Query
						subscription: Subscription
					}
					type Query {
						hello: String!
					}
					type Subscription {
						helloSaid: HelloSaidEvent!
						otherField: Int!
					}
					type HelloSaidEvent {
						msg: String!
					}
			`, &rootResolver{helloSaidResolver: &helloSaidResolver{upstream: closedUpstream(&helloSaidEventResolver{msg: "Hello world!"})}}),
			Query: `subscription { helloSaid { msg } otherField }`,
			ExpectedResults: []gqltesting.TestResponse{
				{
					Errors: []*qerrors.QueryError{{Message: "Anonymous Subscription must select only one top level field.", Locations: []qerrors.Location{{Line: 1, Column: 34}}}},
				},
			},
		},
	})
}

func TestError_subscription_skip_include_top_level_directives(t *testing.T) {
	schema := graphql.MustParseSchema(`
		schema {
			query: Query
			subscription: Subscription
		}
		type Query {
			hello: String!
		}
		type Subscription {
			helloSaid: HelloSaidEvent!
			otherField: Int!
		}
		type HelloSaidEvent {
			msg: String!
		}
	`, &rootResolver{helloSaidResolver: &helloSaidResolver{upstream: closedUpstream(&helloSaidEventResolver{msg: "Hello world!"})}})

	gqltesting.RunSubscribes(t, []*gqltesting.TestSubscription{
		{
			Name:   "Named subscription",
			Schema: schema,
			Query: `
				subscription RequiredRuntimeValidation($bool: Boolean!) {
					helloSaid @include(if: $bool) {
						msg
					}
					otherField @skip(if: $bool)
				}
			`,
			Variables:   map[string]any{"bool": true},
			ExpectedErr: qerrors.Errorf("Subscription \"RequiredRuntimeValidation\" must not use `@skip` or `@include` directives in the top level selection."),
		},
		{
			Name:   "Anonymous subscription",
			Schema: schema,
			Query: `
				subscription ($bool: Boolean!) {
					helloSaid @include(if: $bool) {
						msg
					}
					otherField @skip(if: $bool)
				}
			`,
			Variables:   map[string]any{"bool": true},
			ExpectedErr: qerrors.Errorf("Anonymous Subscription must not use `@skip` or `@include` directives in the top level selection."),
		},
		{
			Name:        "Single field with skip directive",
			Schema:      schema,
			Query:       `subscription RequiredRuntimeValidation($bool: Boolean!) { otherField @skip(if: $bool) }`,
			Variables:   map[string]any{"bool": true},
			ExpectedErr: qerrors.Errorf("Subscription \"RequiredRuntimeValidation\" must not use `@skip` or `@include` directives in the top level selection."),
		},
		{
			Name:        "Single field with include directive",
			Schema:      schema,
			Query:       `subscription RequiredRuntimeValidation($bool: Boolean!) { helloSaid @include(if: $bool) { msg } }`,
			Variables:   map[string]any{"bool": true},
			ExpectedErr: qerrors.Errorf("Subscription \"RequiredRuntimeValidation\" must not use `@skip` or `@include` directives in the top level selection."),
		},
	})
}

const schema = `
	schema {
		subscription: Subscription,
		query: Query
	}

	type Subscription {
		helloSaid: HelloSaidEvent!
		helloSaidNullable: HelloSaidEventNullable
	}

	type HelloSaidEvent {
		msg: String!
	}

	type HelloSaidEventNullable {
		msg: String
	}

	type Query {
		hello: String!
	}
`

type subscriptionsCustomTimeout struct {
	Name string // at least one Query field is required
}

type messageResolver struct{}

func (r messageResolver) Msg() string {
	time.Sleep(5 * time.Millisecond)
	return "failed!"
}

func (r *subscriptionsCustomTimeout) OnTimeout() <-chan *messageResolver {
	c := make(chan *messageResolver)
	go func() {
		c <- &messageResolver{}
		close(c)
	}()

	return c
}

func TestSchemaSubscribe_CustomResolverTimeout(t *testing.T) {
	gqltesting.RunSubscribe(t, &gqltesting.TestSubscription{
		Schema: graphql.MustParseSchema(`
			type Query {
				# at least one Query field is required
				name: String!
			}
			type Subscription {
				onTimeout : Message!
			}

			type Message {
				msg: String!
			}
		`, &subscriptionsCustomTimeout{Name: "test"},
			graphql.SubscribeResolverTimeout(1*time.Nanosecond),
			graphql.UseFieldResolvers()),
		Query: `
			subscription {
				onTimeout { msg }
			}
		`,
		ExpectedResults: []gqltesting.TestResponse{
			{Errors: []*qerrors.QueryError{{Message: "context deadline exceeded"}}},
		},
	})
}

func TestSchemaSubscribe_CustomResolverTimeout_Synctest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		gqltesting.RunSubscribe(t, &gqltesting.TestSubscription{
			Schema: graphql.MustParseSchema(`
				type Query {
					# at least one Query field is required
					name: String!
				}
				type Subscription {
					onTimeout : Message!
				}

				type Message {
					msg: String!
				}
			`, &subscriptionsCustomTimeout{Name: "test"},
				graphql.SubscribeResolverTimeout(1*time.Nanosecond),
				graphql.UseFieldResolvers()),
			Query: `
				subscription {
					onTimeout { msg }
				}
			`,
			ExpectedResults: []gqltesting.TestResponse{
				{Errors: []*qerrors.QueryError{{Message: "context deadline exceeded"}}},
			},
		})
	})
}

type timeoutWhileUnreadRoot struct {
	Name   string
	events <-chan *timeoutWhileUnreadEvent
}

func (r *timeoutWhileUnreadRoot) Event() <-chan *timeoutWhileUnreadEvent {
	return r.events
}

type timeoutWhileUnreadEvent struct {
	entered chan struct{}
}

func (e *timeoutWhileUnreadEvent) Value(ctx context.Context) string {
	if e.entered != nil {
		close(e.entered)
		<-ctx.Done()
	}
	return "ok"
}

func TestSchemaSubscribe_CancelWhileTimeoutErrorPending(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		entered := make(chan struct{})
		events := make(chan *timeoutWhileUnreadEvent, 2)
		events <- &timeoutWhileUnreadEvent{}
		events <- &timeoutWhileUnreadEvent{entered: entered}
		close(events)

		s := graphql.MustParseSchema(`
			type Query { name: String! }
			type Subscription { event: Event! }
			type Event { value: String! }
		`, &timeoutWhileUnreadRoot{events: events},
			graphql.UseFieldResolvers(),
			graphql.SubscribeResolverTimeout(time.Second))

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		responses, err := s.Subscribe(ctx, `subscription { event { value } }`, "", nil)
		if err != nil {
			t.Fatal(err)
		}
		_ = responses // Deliberately leave the first response unread.

		<-entered
		synctest.Wait()
		cancel()
	})
}

func TestSchemaSubscribe_MaxQueryLength(t *testing.T) {
	s := graphql.MustParseSchema(schema, &rootResolver{}, graphql.MaxQueryLength(25))
	query := `
		subscription onHelloSaid {
			helloSaid {
				msg
			}
		}
	`
	expected := fmt.Sprintf("query length %d exceeds the maximum allowed query length of 25 bytes", len(query))

	gqltesting.RunSubscribe(t, &gqltesting.TestSubscription{
		Schema: s,
		Query:  query,
		ExpectedResults: []gqltesting.TestResponse{
			{Errors: []*qerrors.QueryError{{Message: expected}}},
		},
	})
}

type subscriptionsPanicInResolver struct{}

func (r *subscriptionsPanicInResolver) OnPanic() <-chan string {
	panic("subscriptionsPanicInResolver")
}

func TestSchemaSubscribe_PanicInResolver(t *testing.T) {
	noop := log.LoggerFunc(func(_ context.Context, _ any) {})
	r := &struct {
		*subscriptionsPanicInResolver
		Name string
	}{
		subscriptionsPanicInResolver: &subscriptionsPanicInResolver{},
	}
	gqltesting.RunSubscribe(t, &gqltesting.TestSubscription{
		Schema: graphql.MustParseSchema(`
			type Query {
				name: String!
			}
			type Subscription {
				onPanic : String!
			}
		`, r, graphql.UseFieldResolvers(), graphql.Logger(noop)),
		Query: `
			subscription {
				onPanic
			}
		`,
		ExpectedResults: []gqltesting.TestResponse{
			{Errors: []*qerrors.QueryError{{Message: "panic occurred: subscriptionsPanicInResolver"}}},
		},
	})
}

type limitSubscriptionResolver struct {
	calls atomic.Int32
}

func (r *limitSubscriptionResolver) Hello() string { return "hello" }

func (r *limitSubscriptionResolver) HelloSaid(ctx context.Context) <-chan *helloSaidEventResolver {
	r.calls.Add(1)
	c := make(chan *helloSaidEventResolver, 1)
	c <- &helloSaidEventResolver{msg: "Hello world!"}
	close(c)
	return c
}

func subscriptionFragmentChainQuery(n int) string {
	var b strings.Builder
	b.WriteString("fragment f0 on Subscription { helloSaid { msg } }\n")
	for i := 1; i <= n; i++ {
		fmt.Fprintf(&b, "fragment f%d on Subscription { ...f%d ...f%d }\n", i, i-1, i-1)
	}
	fmt.Fprintf(&b, "subscription { ...f%d }", n)
	return b.String()
}

func TestSubscribeMaxSelections(t *testing.T) {
	const sdl = `
		schema { query: Query subscription: Subscription }
		type Query { hello: String! }
		type Subscription { helloSaid: HelloSaidEvent! }
		type HelloSaidEvent { msg: String! }
	`

	collect := func(t *testing.T, c <-chan any) []*graphql.Response {
		t.Helper()
		var got []*graphql.Response
		timeout := time.After(5 * time.Second)
		for {
			select {
			case v, ok := <-c:
				if !ok {
					return got
				}
				got = append(got, v.(*graphql.Response))
			case <-timeout:
				t.Fatal("response channel was not closed")
			}
		}
	}

	t.Run("over limit returns an error and does not call the resolver", func(t *testing.T) {
		res := &limitSubscriptionResolver{}
		s := graphql.MustParseSchema(sdl, res)

		c, err := s.Subscribe(context.Background(), subscriptionFragmentChainQuery(17), "", nil)
		if err != nil {
			t.Fatal(err)
		}
		got := collect(t, c)
		if len(got) != 1 || len(got[0].Errors) != 1 || !errors.Is(got[0].Errors[0], graphql.ErrTooManySelections) {
			t.Fatalf("expected a single ErrTooManySelections response, got: %+v", got)
		}
		if n := res.calls.Load(); n != 0 {
			t.Fatalf("subscription resolver was called %d times, want 0", n)
		}
	})

	t.Run("custom limit is propagated", func(t *testing.T) {
		res := &limitSubscriptionResolver{}
		s := graphql.MustParseSchema(sdl, res, graphql.MaxSelections(5))

		c, err := s.Subscribe(context.Background(), subscriptionFragmentChainQuery(3), "", nil)
		if err != nil {
			t.Fatal(err)
		}
		got := collect(t, c)
		if len(got) != 1 || len(got[0].Errors) != 1 || !errors.Is(got[0].Errors[0], graphql.ErrTooManySelections) {
			t.Fatalf("expected a single ErrTooManySelections response, got: %+v", got)
		}
		if n := res.calls.Load(); n != 0 {
			t.Fatalf("subscription resolver was called %d times, want 0", n)
		}
	})

	t.Run("under limit delivers events", func(t *testing.T) {
		res := &limitSubscriptionResolver{}
		s := graphql.MustParseSchema(sdl, res)

		c, err := s.Subscribe(context.Background(), subscriptionFragmentChainQuery(3), "", nil)
		if err != nil {
			t.Fatal(err)
		}
		got := collect(t, c)
		if len(got) != 1 || len(got[0].Errors) != 0 {
			t.Fatalf("expected a single successful response, got: %+v", got)
		}
		if want := `{"helloSaid":{"msg":"Hello world!"}}`; string(got[0].Data) != want {
			t.Fatalf("got %s, want %s", got[0].Data, want)
		}
		if n := res.calls.Load(); n != 1 {
			t.Fatalf("subscription resolver was called %d times, want 1", n)
		}
	})
}

func TestSubscriptionResolverErrorPath(t *testing.T) {
	// subscribe runs the subscription and returns the single response it produces.
	subscribe := func(t *testing.T, r *rootResolver, query string) *graphql.Response {
		t.Helper()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		c, err := graphql.MustParseSchema(schema, r).Subscribe(ctx, query, "", nil)
		if err != nil {
			t.Fatalf("Subscribe: %s", err)
		}
		var resps []*graphql.Response
		for res := range c {
			resps = append(resps, res.(*graphql.Response))
		}
		if len(resps) != 1 {
			t.Fatalf("expected exactly one response, got %d", len(resps))
		}
		if len(resps[0].Errors) != 1 {
			t.Fatalf("expected exactly one error, got %+v", resps[0].Errors)
		}
		return resps[0]
	}

	const query = `subscription { helloSaid { msg } }`

	t.Run("plain error", func(t *testing.T) {
		resp := subscribe(t, &rootResolver{helloSaidResolver: &helloSaidResolver{err: errResolver}}, query)

		if got, want := resp.Errors[0].Path, []any{"helloSaid"}; !reflect.DeepEqual(got, want) {
			t.Errorf("unexpected path: got %v, want %v", got, want)
		}
		if got := resp.Errors[0].ResolverError; got != errResolver {
			t.Errorf("unexpected resolver error: got %v, want %v", got, errResolver)
		}
		const want = `{"errors":[{"message":"resolver error","path":["helloSaid"]}]}`
		if got, err := json.Marshal(resp); err != nil {
			t.Fatalf("marshal response: %s", err)
		} else if string(got) != want {
			t.Errorf("unexpected JSON: got %s, want %s", got, want)
		}
	})

	t.Run("alias", func(t *testing.T) {
		resp := subscribe(t, &rootResolver{helloSaidResolver: &helloSaidResolver{err: errResolver}}, `subscription { hi: helloSaid { msg } }`)

		if got, want := resp.Errors[0].Path, []any{"hi"}; !reflect.DeepEqual(got, want) {
			t.Errorf("unexpected path: got %v, want %v", got, want)
		}
	})

	t.Run("query error without path", func(t *testing.T) {
		resolverErr := &qerrors.QueryError{Message: "boom"}
		resp := subscribe(t, &rootResolver{helloSaidResolver: &helloSaidResolver{err: resolverErr}}, query)

		if got, want := resp.Errors[0].Path, []any{"helloSaid"}; !reflect.DeepEqual(got, want) {
			t.Errorf("unexpected path: got %v, want %v", got, want)
		}
		if resolverErr.Path != nil {
			t.Errorf("the resolver's error was modified: path is %v, want nil", resolverErr.Path)
		}
	})

	t.Run("query error with path", func(t *testing.T) {
		resolverErr := &qerrors.QueryError{Message: "boom", Path: []any{"custom", 1}}
		resp := subscribe(t, &rootResolver{helloSaidResolver: &helloSaidResolver{err: resolverErr}}, query)

		if got, want := resp.Errors[0].Path, []any{"custom", 1}; !reflect.DeepEqual(got, want) {
			t.Errorf("unexpected path: got %v, want %v", got, want)
		}
	})

	t.Run("nil query error in non-nil error interface", func(t *testing.T) {
		var resolverErr *qerrors.QueryError
		resp := subscribe(t, &rootResolver{helloSaidResolver: &helloSaidResolver{err: resolverErr}}, query)

		if got, want := resp.Errors[0].Message, "<nil>"; got != want {
			t.Errorf("unexpected message: got %q, want %q", got, want)
		}
		if got, want := resp.Errors[0].Path, []any{"helloSaid"}; !reflect.DeepEqual(got, want) {
			t.Errorf("unexpected path: got %v, want %v", got, want)
		}
	})

	t.Run("nullable root field", func(t *testing.T) {
		resp := subscribe(t, &rootResolver{helloSaidNullableResolver: &helloSaidNullableResolver{err: errResolver}}, `subscription { helloSaidNullable { msg } }`)

		if got, want := resp.Errors[0].Path, []any{"helloSaidNullable"}; !reflect.DeepEqual(got, want) {
			t.Errorf("unexpected path: got %v, want %v", got, want)
		}
		if got, want := string(resp.Data), `{"helloSaidNullable":null}`; got != want {
			t.Errorf("unexpected data: got %s, want %s", got, want)
		}
	})

	t.Run("reused query error", func(t *testing.T) {
		resolverErr := &qerrors.QueryError{Message: "boom"}
		r := &rootResolver{helloSaidResolver: &helloSaidResolver{err: resolverErr}}

		first := subscribe(t, r, `subscription { first: helloSaid { msg } }`)
		second := subscribe(t, r, `subscription { second: helloSaid { msg } }`)

		if got, want := first.Errors[0].Path, []any{"first"}; !reflect.DeepEqual(got, want) {
			t.Errorf("unexpected path in first response: got %v, want %v", got, want)
		}
		if got, want := second.Errors[0].Path, []any{"second"}; !reflect.DeepEqual(got, want) {
			t.Errorf("unexpected path in second response: got %v, want %v", got, want)
		}
		if resolverErr.Path != nil {
			t.Errorf("the resolver's error was modified: path is %v, want nil", resolverErr.Path)
		}
	})
}
