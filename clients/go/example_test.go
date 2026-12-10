package kilerstack_test

import (
	"context"
	"fmt"
	"log"
	"time"

	ks "github.com/kilerstack/kilerstack/clients/go"
)

// These examples compile with the tests. They have no Output line, so they do not run: they need a project.

func Example() {
	ctx := context.Background()
	c, err := ks.NewClient("https://myproject.base.example.com", "ANON_KEY")
	if err != nil {
		log.Fatal(err)
	}
	defer c.Close()

	if _, err := c.Auth.SignInWithPassword(ctx, ks.Credentials{Email: "me@example.com", Password: "a long password"}); err != nil {
		log.Fatal(err)
	}

	type Todo struct {
		ID    int64  `json:"id"`
		Title string `json:"title"`
		Done  bool   `json:"done"`
	}
	var todos []Todo
	if _, err := c.From("todos").Select("*").Eq("done", false).Order("id").Limit(20).Scan(ctx, &todos); err != nil {
		log.Fatal(err)
	}
	fmt.Println(len(todos))
}

func ExampleTable_Upsert() {
	ctx := context.Background()
	c, _ := ks.NewClient("https://myproject.base.example.com", "ANON_KEY")
	_, err := c.From("profiles").
		Upsert(map[string]any{"id": 1, "nick": "ann"}, ks.OnConflict("id")).
		Execute(ctx)
	fmt.Println(err)
}

func ExampleFileAPI_Upload() {
	ctx := context.Background()
	c, _ := ks.NewClient("https://myproject.base.example.com", "ANON_KEY")
	files := c.Storage.From("avatars")
	if _, err := files.Upload(ctx, "me.png", nil, &ks.FileOptions{ContentType: "image/png", Upsert: true}); err != nil {
		log.Fatal(err)
	}
	fmt.Println(files.PublicURL("me.png", &ks.PublicURLOptions{Transform: &ks.Transform{Width: 64, Height: 64}}))
	link, _ := files.CreateSignedURL(ctx, "me.png", time.Hour, nil)
	fmt.Println(link)
}

func ExampleFunctions_Invoke() {
	ctx := context.Background()
	c, _ := ks.NewClient("https://myproject.base.example.com", "ANON_KEY")
	res, err := c.Functions.Invoke(ctx, "hello", &ks.InvokeOptions{Body: map[string]any{"name": "Ann"}})
	if err != nil {
		log.Fatal(err)
	}
	var out struct{ Message string }
	_ = res.JSON(&out)
	fmt.Println(out.Message)
}

func ExampleChannel_OnPostgresChanges() {
	ctx := context.Background()
	c, _ := ks.NewClient("https://myproject.base.example.com", "ANON_KEY")
	defer c.Close()
	ch := c.Realtime.Channel("todos-feed").
		OnPostgresChanges(ks.PostgresChangesFilter{Event: "*", Table: "todos"}, func(ch ks.PostgresChange) {
			fmt.Println(ch.EventType, ch.New)
		})
	if err := ch.Subscribe(ctx); err != nil {
		log.Fatal(err)
	}
}
