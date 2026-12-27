// Package builtins blank-imports all built-in note types so they self-register.
package builtins

import (
	_ "github.com/i5heu/MentisEterna/pkg/notetype/example"
	_ "github.com/i5heu/MentisEterna/pkg/notetype/gridfinity"
	_ "github.com/i5heu/MentisEterna/pkg/notetype/home"
	_ "github.com/i5heu/MentisEterna/pkg/notetype/index"
	_ "github.com/i5heu/MentisEterna/pkg/notetype/llminferencer"
	_ "github.com/i5heu/MentisEterna/pkg/notetype/mastodon"
	_ "github.com/i5heu/MentisEterna/pkg/notetype/print"
	_ "github.com/i5heu/MentisEterna/pkg/notetype/recipe"
	_ "github.com/i5heu/MentisEterna/pkg/notetype/recipeoverview"
	_ "github.com/i5heu/MentisEterna/pkg/notetype/rss"
	_ "github.com/i5heu/MentisEterna/pkg/notetype/table"
	_ "github.com/i5heu/MentisEterna/pkg/notetype/task"
	_ "github.com/i5heu/MentisEterna/pkg/notetype/taskoverview"
	_ "github.com/i5heu/MentisEterna/pkg/notetype/want"
)
