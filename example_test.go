package ioc_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/luminyra/ioc"
)

// OrderDB stands in for a connection to the order database.
type OrderDB struct {
	dsn     string
	offline bool
}

func (db *OrderDB) Close() error {
	fmt.Println("closing", db.dsn)
	return nil
}

func (db *OrderDB) Check(context.Context) error {
	if db.offline {
		return errors.New("connection lost")
	}
	return nil
}

func Example() {
	type Config struct{ DSN string }
	type OrderService struct{ db *OrderDB }

	c := ioc.New()
	c.Supply(&Config{DSN: "postgres://localhost/orders"})
	c.Provide(func(c *ioc.Container) (*OrderDB, error) {
		cfg, err := c.Resolve[*Config]()
		if err != nil {
			return nil, err
		}
		fmt.Println("connecting to", cfg.DSN)
		return &OrderDB{dsn: cfg.DSN}, nil
	})
	c.Provide(func(c *ioc.Container) (*OrderService, error) {
		db, err := c.Resolve[*OrderDB]()
		if err != nil {
			return nil, err
		}
		return &OrderService{db: db}, nil
	})

	fmt.Println("registered:", len(c.Registered()), "built:", len(c.Built()))
	orders := c.MustResolve[*OrderService]()
	fmt.Println("same instance:", orders == c.MustResolve[*OrderService]())
	fmt.Println("built:", len(c.Built()))

	// OrderDB implements io.Closer, so Close releases the order connection.
	if err := c.Close(context.Background()); err != nil {
		panic(err)
	}
	// Output:
	// registered: 3 built: 1
	// connecting to postgres://localhost/orders
	// same instance: true
	// built: 3
	// closing postgres://localhost/orders
}

func ExampleContainer_Close() {
	c := ioc.New()
	// Adopt hands the databases to the container, so Close closes them.
	ioc.Key[*OrderDB]("orders.primary").Adopt(c, &OrderDB{dsn: "postgres://primary/orders"})
	ioc.Key[*OrderDB]("orders.replica").Adopt(c, &OrderDB{dsn: "postgres://replica/orders"})

	if err := c.Close(context.Background()); err != nil {
		panic(err)
	}
	// Output:
	// closing postgres://replica/orders
	// closing postgres://primary/orders
}

func ExampleKey() {
	primary := ioc.Key[*OrderDB]("orders.primary")
	replica := ioc.Key[*OrderDB]("orders.replica")

	c := ioc.New()
	primary.Supply(c, &OrderDB{dsn: "postgres://primary/orders"})
	replica.Supply(c, &OrderDB{dsn: "postgres://replica/orders"})

	db, err := replica.Resolve(c) // The result is an *OrderDB.
	fmt.Println(db.dsn, err)
	// Output: postgres://replica/orders <nil>
}

func ExampleContainer_Check() {
	c := ioc.New()
	// OrderDB.Check reports a lost connection when the database is offline.
	ioc.Key[*OrderDB]("orders.primary").Supply(c, &OrderDB{})
	ioc.Key[*OrderDB]("orders.replica").Supply(c, &OrderDB{offline: true})

	health := c.Check(context.Background())
	for _, name := range slices.Sorted(maps.Keys(health)) {
		if err := health[name]; err != nil {
			fmt.Println(name, err)
		} else {
			fmt.Println(name, "ok")
		}
	}
	// Output:
	// orders.primary ok
	// orders.replica connection lost
}

func ExampleKey_errors() {
	c := ioc.New()
	orders := ioc.Key[string]("orders")
	payments := ioc.Key[string]("payments")
	orders.Provide(c, payments.Resolve)
	payments.Provide(c, orders.Resolve)

	_, err := orders.Resolve(c)
	fmt.Println(errors.Is(err, ioc.ErrCycle), err)

	ioc.Key[*OrderDB]("orders.primary").Supply(c, &OrderDB{})
	_, err = ioc.Key[string]("orders.primary").Resolve(c)
	fmt.Println(errors.Is(err, ioc.ErrTypeMismatch), err)
	// Output:
	// true ioc: dependency cycle: orders -> payments -> orders
	// true ioc: type mismatch: service "orders.primary" is *ioc_test.OrderDB, not string
}

func ExampleContainer_Need() {
	type Config struct{ DSN string }
	type OrderService struct{ db *OrderDB }

	c := ioc.New()
	c.Provide(func(c *ioc.Container) (*OrderDB, error) {
		return &OrderDB{dsn: c.Need[*Config]().DSN}, nil
	})
	c.Provide(func(c *ioc.Container) (*OrderService, error) {
		return &OrderService{db: c.Need[*OrderDB]()}, nil
	})

	// *Config was never supplied, so both providers stop at their Need.
	_, err := c.Resolve[*OrderService]()
	fmt.Println(err)
	// Output:
	// ioc: build "*ioc_test.OrderService": ioc: build "*ioc_test.OrderDB": ioc: service not found: "*ioc_test.Config"
}
