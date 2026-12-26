// Package neorouter connects an app to a NeoRouter: the device sign-in that
// fetches a key, the server-wide connection kept in the environment, what the
// router offers for each kind of work, and the client for its API (models,
// embeddings, images, web search and cloud sandboxes).
//
// An app describes itself with Options and keeps what is its own: where a
// person's connection is stored, who may change it and the HTTP routes. Chat
// models are reached through llm/providers, mailboxes through servicemail.
package neorouter
