package mailstore

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Operation is an internal backend-to-backend Maildir operation. Routing is
// performed before filesystem access; receivers use an unrouted Store after
// checking the current directory generation and the operation's account scope.
type Operation struct {
	Kind   string   `json:"kind"`
	Email  string   `json:"email,omitempty"`
	Folder string   `json:"folder,omitempty"`
	Other  string   `json:"other,omitempty"`
	Path   string   `json:"path,omitempty"`
	ID     string   `json:"id,omitempty"`
	Flags  []string `json:"flags,omitempty"`
	Data   []byte   `json:"data,omitempty"`
}

type Result struct {
	Path    string   `json:"path,omitempty"`
	Size    int64    `json:"size,omitempty"`
	Data    []byte   `json:"data,omitempty"`
	Folders []string `json:"folders,omitempty"`
}

// Router returns handled=false only after verifying that this backend is the
// current owner. An error must never fall back to local filesystem access.
type Router interface {
	Route(Operation) (Result, bool, error)
}

func (s *Store) SetRouter(router Router) { s.router = router }

// Local preserves the blob backend while bypassing routing for a checked RPC.
func (s *Store) Local() *Store { copy := *s; copy.router = nil; return &copy }

func (s *Store) route(op Operation) (Result, bool, error) {
	if s.router == nil {
		return Result{}, false, nil
	}
	return s.router.Route(op)
}

// AccountPath normalizes a database path without allowing it to escape Root.
func (s *Store) AccountPath(path string) (string, string, error) {
	root, err := filepath.Abs(s.Root)
	if err != nil {
		return "", "", err
	}
	abs := path
	if !filepath.IsAbs(abs) {
		abs = filepath.Join(root, abs)
	}
	rel, err := filepath.Rel(root, abs)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", "", fmt.Errorf("mailstore path is outside the shared root")
	}
	parts := strings.SplitN(rel, string(filepath.Separator), 2)
	if len(parts) != 2 || !strings.Contains(parts[0], "@") {
		return "", "", fmt.Errorf("mailstore path has no account scope")
	}
	return parts[0], rel, nil
}

// ValidateScope is required at the RPC boundary, even for trusted peers. It
// prevents a route for one account from being used for another account's files.
func (s *Store) ValidateScope(op Operation, email string) error {
	switch op.Kind {
	case "ensure-user", "ensure-folder", "deliver", "deliver-once", "deliver-gzip", "list-folders", "rename-folder", "remove-folder", "archive", "unarchive":
		if op.Email == "" {
			return fmt.Errorf("mailstore operation requires an account")
		}
	case "read", "delete", "flags":
	default:
		return fmt.Errorf("unknown mailstore operation")
	}
	switch op.Kind {
	case "read", "delete", "flags", "archive", "unarchive":
		if op.Path == "" {
			return fmt.Errorf("mailstore operation requires a path")
		}
	case "remove-folder", "rename-folder":
		if strings.TrimSpace(op.Folder) == "" || (op.Kind == "rename-folder" && strings.TrimSpace(op.Other) == "") {
			return fmt.Errorf("mailstore operation requires a folder")
		}
	}
	if !strings.Contains(email, "@") || strings.ContainsAny(email, "/\\\x00") {
		return fmt.Errorf("invalid mailstore account")
	}
	if op.Email != "" && !strings.EqualFold(op.Email, email) {
		return fmt.Errorf("mailstore account mismatch")
	}
	if op.Path != "" {
		owner, _, err := s.AccountPath(op.Path)
		if err != nil {
			return err
		}
		if !strings.EqualFold(owner, email) {
			return fmt.Errorf("mailstore path account mismatch")
		}
		if err = s.noSymlinks(s.Abs(op.Path)); err != nil {
			return err
		}
	}
	root := s.UserRoot(email)
	if err := s.noSymlinks(root); err != nil {
		return err
	}
	for _, folder := range []string{op.Folder, op.Other} {
		if strings.ContainsAny(folder, "/\\\x00") || strings.TrimSpace(folder) == "." || strings.TrimSpace(folder) == ".." {
			return fmt.Errorf("invalid Maildir++ folder")
		}
		if folder == "" {
			continue
		}
		path := filepath.Join(root, "."+folder)
		rel, err := filepath.Rel(root, path)
		if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return fmt.Errorf("mailstore folder escapes account")
		}
		if err = s.noSymlinks(path); err != nil {
			return err
		}
		// EnsureFolder accepts a leading dot and trims whitespace, whereas
		// rename/remove prepend a dot. Validate both representations.
		name := strings.TrimSpace(folder)
		if !strings.HasPrefix(name, ".") {
			name = "." + name
		}
		if err = s.noSymlinks(filepath.Join(root, name)); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) noSymlinks(path string) error {
	root, err := filepath.Abs(s.Root)
	if err != nil {
		return err
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	rel, err := filepath.Rel(root, abs)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("mailstore path escapes root")
	}
	current := root
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("mailstore symlink is not allowed in a routed operation")
		}
	}
	return nil
}

func (s *Store) Execute(op Operation) (Result, error) {
	var result Result
	var err error
	switch op.Kind {
	case "ensure-user":
		result.Path, err = s.EnsureUser(op.Email)
	case "ensure-folder":
		result.Path, err = s.EnsureFolder(op.Email, op.Folder)
	case "deliver":
		result.Path, result.Size, err = s.Deliver(op.Email, op.Folder, op.Data)
	case "deliver-once":
		result.Path, result.Size, err = s.DeliverOnce(op.Email, op.Folder, op.ID, op.Data)
	case "deliver-gzip":
		result.Path, result.Size, err = s.DeliverGzip(op.Email, op.Folder, op.Data)
	case "archive":
		result.Path, result.Size, result.Data, err = s.MoveToArchive(op.Email, op.Path)
	case "unarchive":
		result.Path, result.Size, result.Data, err = s.UnarchiveToFolder(op.Email, op.Path, op.Folder)
	case "read":
		result.Data, err = s.Read(op.Path)
	case "delete":
		err = s.Delete(op.Path)
	case "flags":
		result.Path, err = s.MoveToCur(op.Path, op.Flags)
	case "list-folders":
		result.Folders, err = s.ListFolders(op.Email)
	case "rename-folder":
		err = s.RenameFolder(op.Email, op.Folder, op.Other)
	case "remove-folder":
		err = s.RemoveFolder(op.Email, op.Folder)
	default:
		err = fmt.Errorf("unknown mailstore operation")
	}
	return result, err
}

// WithRouter clones a store without altering the shared instance's router.
func (s *Store) WithRouter(router Router) *Store { copy := *s; copy.router = router; return &copy }
