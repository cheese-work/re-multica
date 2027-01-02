package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/multica-ai/multica/server/internal/cli"
)

const projectFoldersAPI = "/api/project-folders"

type projectFolder struct {
	ID          string  `json:"id"`
	WorkspaceID string  `json:"workspace_id"`
	Name        string  `json:"name"`
	ParentID    *string `json:"parent_id"`
	Path        string  `json:"path"`
}

type projectFolderTree struct {
	Folders []projectFolder `json:"folders"`
	Filed   []struct {
		ProjectID string `json:"project_id"`
		FolderID  string `json:"folder_id"`
	} `json:"filed"`
	byID map[string]projectFolder
}

func newProjectFolderCommand() *cobra.Command {
	cmd := &cobra.Command{Use: "folder", Short: "Work with project folders"}
	list := &cobra.Command{
		Use: "list [folder]", Short: "List folders or look up a folder by ID, name or path",
		Args: cobra.MaximumNArgs(1), RunE: runProjectFolderList,
	}
	create := &cobra.Command{
		Use: "create <name>", Short: "Create or reuse a folder under the specified parent",
		Args: exactArgs(1), RunE: runProjectFolderCreate,
	}
	list.Flags().String("output", "table", "Output format: table or json")
	create.Flags().String("parent", "", "Parent folder ID, name or path (defaults to the workspace root)")
	create.Flags().String("output", "json", "Output format: table or json")
	cmd.AddCommand(list, create)
	return cmd
}

func loadProjectFolders(ctx context.Context, client *cli.APIClient) (projectFolderTree, error) {
	var tree projectFolderTree
	if err := client.GetJSON(ctx, projectFoldersAPI, &tree); err != nil {
		return tree, fmt.Errorf("list project folders (check workspace access and server support): %w", err)
	}
	tree.byID = make(map[string]projectFolder, len(tree.Folders))
	for _, f := range tree.Folders {
		tree.byID[f.ID] = f
	}
	for i, f := range tree.Folders {
		tree.Folders[i].Path = tree.path(f.ID)
		tree.byID[f.ID] = tree.Folders[i]
	}
	return tree, nil
}

var folderPathEscaper = strings.NewReplacer("%", "%25", "/", "%2F")

func (tree projectFolderTree) path(id string) string {
	parts := make([]string, 0, 4)
	for id != "" {
		folder, ok := tree.byID[id]
		if !ok || len(parts) >= len(tree.byID) {
			return ""
		}
		if folder.Path != "" {
			parts = append(parts, folder.Path)
			break
		}
		parts = append(parts, "/"+folderPathEscaper.Replace(folder.Name))
		id = folderParentID(folder)
	}
	for left, right := 0, len(parts)-1; left < right; left, right = left+1, right-1 {
		parts[left], parts[right] = parts[right], parts[left]
	}
	return strings.Join(parts, "")
}

func folderParentID(folder projectFolder) string {
	if folder.ParentID == nil {
		return ""
	}
	return *folder.ParentID
}

func (tree projectFolderTree) projectFolder(projectID string) string {
	for _, item := range tree.Filed {
		if item.ProjectID == projectID {
			return item.FolderID
		}
	}
	return ""
}

func (tree projectFolderTree) resolve(ref string) (projectFolder, error) {
	ref = strings.TrimSpace(ref)
	if folder, ok := tree.byID[strings.ToLower(ref)]; ok {
		return folder, nil
	}
	if ref == "" {
		return projectFolder{}, fmt.Errorf("folder ID, name or path is required")
	}
	var match projectFolder
	for _, f := range tree.Folders {
		matches := strings.EqualFold(f.Name, ref)
		if strings.Contains(ref, "/") {
			matches = strings.EqualFold(f.Path, "/"+strings.TrimPrefix(ref, "/"))
		}
		if matches {
			if match.ID != "" {
				return projectFolder{}, fmt.Errorf("ambiguous folder %q; use its full path or ID", ref)
			}
			match = f
		}
	}
	if match.ID == "" {
		return projectFolder{}, fmt.Errorf("folder %q not found in this workspace", ref)
	}
	return match, nil
}

func printProjectFolders(cmd *cobra.Command, folders []projectFolder, result any) error {
	if mustString(cmd, "output") != "table" {
		return cli.PrintJSON(os.Stdout, result)
	}
	rows := make([][]string, 0, len(folders))
	for _, f := range folders {
		rows = append(rows, []string{f.ID, f.Path})
	}
	cli.PrintTable(os.Stdout, []string{"ID", "PATH"}, rows)
	return nil
}

func runProjectFolderList(cmd *cobra.Command, args []string) error {
	client, err := newAPIClient(cmd)
	if err != nil {
		return err
	}
	ctx, cancel := cli.APIContext(cmd.Context())
	defer cancel()
	tree, err := loadProjectFolders(ctx, client)
	if err != nil {
		return err
	}
	if len(args) == 0 {
		return printProjectFolders(cmd, tree.Folders, tree)
	}
	folder, err := tree.resolve(args[0])
	if err != nil {
		return err
	}
	return printProjectFolders(cmd, []projectFolder{folder}, folder)
}

func runProjectFolderCreate(cmd *cobra.Command, args []string) error {
	client, err := newAPIClient(cmd)
	if err != nil {
		return err
	}
	ctx, cancel := cli.APIContext(cmd.Context())
	defer cancel()
	tree, err := loadProjectFolders(ctx, client)
	if err != nil {
		return err
	}
	name := strings.TrimSpace(args[0])
	var parent projectFolder
	body := map[string]any{"name": args[0]}
	if cmd.Flags().Changed("parent") {
		parent, err = tree.resolve(mustString(cmd, "parent"))
		if err != nil {
			return err
		}
		body["parent_id"] = parent.ID
	}
	find := func(tree projectFolderTree) (projectFolder, bool) {
		for _, folder := range tree.Folders {
			if folderParentID(folder) == parent.ID && strings.EqualFold(folder.Name, name) {
				return folder, true
			}
		}
		return projectFolder{}, false
	}
	if existing, ok := find(tree); ok {
		return printProjectFolders(cmd, []projectFolder{existing}, existing)
	}

	var folder projectFolder
	err = client.PostJSON(ctx, projectFoldersAPI, body, &folder)
	if err != nil {
		// Another caller may have created this sibling after our list.
		var apiErr *cli.HTTPError
		if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusConflict {
			current, listErr := loadProjectFolders(ctx, client)
			if listErr != nil {
				return listErr
			}
			if existing, ok := find(current); ok {
				return printProjectFolders(cmd, []projectFolder{existing}, existing)
			}
		}
		return fmt.Errorf("create project folder: %w", err)
	}
	folder.Path = parent.Path + "/" + folderPathEscaper.Replace(folder.Name)
	return printProjectFolders(cmd, []projectFolder{folder}, folder)
}

func runProjectFolderFile(cmd *cobra.Command, ref string) error {
	client, err := newAPIClient(cmd)
	if err != nil {
		return err
	}
	ctx, cancel := cli.APIContext(cmd.Context())
	defer cancel()
	project, err := resolveProjectID(ctx, client, ref)
	if err != nil {
		return fmt.Errorf("resolve project: %w", err)
	}
	tree, err := loadProjectFolders(ctx, client)
	if err != nil {
		return err
	}
	folder, err := tree.resolve(mustString(cmd, "folder"))
	if err != nil {
		return err
	}
	var result map[string]any
	if err := client.GetJSON(ctx, "/api/projects/"+project.ID, &result); err != nil {
		return fmt.Errorf("get project: %w", err)
	}
	if tree.projectFolder(project.ID) != folder.ID {
		body := map[string]string{"project_id": project.ID, "folder_id": folder.ID}
		if err := client.PostJSON(ctx, projectFoldersAPI+"/file", body, nil); err != nil {
			return fmt.Errorf("move project %s: %w", project.ID, err)
		}
	}
	result["folder_id"], result["folder_path"] = folder.ID, folder.Path
	if mustString(cmd, "output") == "table" {
		cli.PrintTable(os.Stdout, []string{"ID", "TITLE", "STATUS", "FOLDER"},
			[][]string{{project.ID, strVal(result, "title"), strVal(result, "status"), folder.Path}})
		return nil
	}
	return cli.PrintJSON(os.Stdout, result)
}
