// Package kilerstack is a client for one kilerstack project: Auth, the Data API (PostgREST),
// Storage, Edge Functions and Realtime.
//
// It follows the shape of supabase-js, and it has no dependency outside the Go standard library.
// The Supabase client libraries work with kilerstack too; use this one when you want a typed Go client.
//
//	c, err := kilerstack.NewClient("https://myproject.base.example.com", anonKey)
//	if err != nil { ... }
//	defer c.Close()
//
//	_, err = c.Auth.SignInWithPassword(ctx, kilerstack.Credentials{Email: "me@example.com", Password: "a long password"})
//
//	var todos []Todo
//	_, err = c.From("todos").Select("*").Eq("done", false).Order("id").Scan(ctx, &todos)
//
// Every call takes a context.Context. Errors from the server are *APIError (or *FunctionsError for Edge Functions).
package kilerstack
