// Package repository stores the news ids seen per rule and symbol in SQLite.
//
// Contract: like alerts Insert and rules SaveState, every write of a per-rule row
// skips rules that no longer exist (INSERT … SELECT … WHERE EXISTS (SELECT 1 FROM
// rules …)). The news worker commits without the engine lock, so a rule can be
// deleted mid-step; a plain insert would fail the foreign key and the commit.
package repository
