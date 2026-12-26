package main

import (
	"fmt"
	"net/http"

	"github.com/spf13/cobra"
)

func init() { addDocSkillActions(docCmd, docCommentCmd, skillCmd) }

func addDocSkillActions(doc, comment, skill *cobra.Command) {
	addRemovalAction(doc, "delete <doc>", "Delete a doc", 1,
		func(cmd *cobra.Command, args []string) error {
			return docAction(cmd, args[0], func(s apiRun, docID string) error {
				if err := confirmRemoval(cmd, fmt.Sprintf("Delete doc %s?", args[0])); err != nil {
					return err
				}
				return sendAndPrint(s.ctx, cmd, s.client, http.MethodDelete, apiPath("/api/docs/%s", docID), nil, "Doc deleted.")
			})
		})
	for verb, done := range map[string]string{"resolve": "Discussion resolved.", "reopen": "Discussion reopened."} {
		short := "Resolve a doc discussion"
		if verb == "reopen" {
			short = "Reopen a resolved doc discussion"
		}
		addAction(comment, verb+" <doc> <comment-id>", short, 2,
			func(cmd *cobra.Command, args []string) error {
				return docAction(cmd, args[0], func(s apiRun, docID string) error {
					return sendAndPrint(s.ctx, cmd, s.client, http.MethodPost, apiPath("/api/docs/%s/comments/%s/"+verb, docID, args[1]), nil, done)
				})
			})
	}

	version := &cobra.Command{Use: "version", Short: "See and restore earlier versions of a skill"}
	skill.AddCommand(version)
	addAction(version, "list <skill-id>", "List a skill's versions", 1, getAction("/api/skills/%s/versions"))
	addAction(version, "get <skill-id> <version>", "Show one version of a skill", 2, getAction("/api/skills/%s/versions/%s"))
	addAction(version, "restore <skill-id> <version>", "Make an earlier version current", 2,
		func(cmd *cobra.Command, args []string) error {
			return oneRequest(cmd, http.MethodPost, apiPath("/api/skills/%s/versions/%s/restore", args...), nil, "Version restored.")
		})
}

func docAction(cmd *cobra.Command, ref string, run func(s apiRun, docID string) error) error {
	client, ctx, cancel, err := apiSession(cmd)
	if err != nil {
		return err
	}
	defer cancel()
	docID, err := resolveDocRef(ctx, client, ref, false)
	if err != nil {
		return err
	}
	return run(apiRun{client, ctx}, docID)
}
