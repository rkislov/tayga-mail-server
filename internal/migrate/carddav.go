package migrate

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"strings"

	"github.com/emersion/go-vcard"
	"github.com/emersion/go-webdav"
	"github.com/emersion/go-webdav/carddav"
	"github.com/tayga/tms/internal/storage"
)

type cardOptions struct {
	SkipTLSVerify   bool   `json:"skip_tls_verify"`
	AddressBookPath string `json:"addressbook_path"`
	LocalName       string `json:"local_name"`
}

func (s *Service) runCardDAV(ctx context.Context, job *Job) error {
	if err := s.checkImportLease(ctx, job); err != nil {
		return err
	}
	password, err := decryptPassword(s.key, job.PasswordCiphertext)
	if err != nil {
		return err
	}
	user, err := s.store.GetUserByID(ctx, job.UserID)
	if err != nil {
		return err
	}
	if !user.Enabled {
		return fmt.Errorf("local account unavailable")
	}
	if err := s.store.EnsureDAVDefaults(ctx, user.ID); err != nil {
		return err
	}

	var opts cardOptions
	_ = json.Unmarshal([]byte(job.Options), &opts)
	localName := strings.TrimSpace(opts.LocalName)
	if localName == "" {
		localName = "default"
	}

	baseClient, err := davHTTPClient(job.URL, opts.SkipTLSVerify)
	if err != nil {
		return err
	}
	defer baseClient.Transport.(interface{ CloseIdleConnections() }).CloseIdleConnections()
	httpClient := webdav.HTTPClientWithBasicAuth(baseClient, job.Username, password)
	cli, err := carddav.NewClient(httpClient, job.URL)
	if err != nil {
		return err
	}
	principal, err := cli.FindCurrentUserPrincipal(ctx)
	if err != nil {
		return fmt.Errorf("principal: %w", err)
	}
	home, err := cli.FindAddressBookHomeSet(ctx, principal)
	if err != nil {
		return fmt.Errorf("addressbook-home: %w", err)
	}
	books, err := cli.FindAddressBooks(ctx, home)
	if err != nil {
		return fmt.Errorf("find addressbooks: %w", err)
	}

	if err = s.checkImportLease(ctx, job); err != nil {
		return err
	}
	dbBook, err := s.store.EnsureAddressBook(ctx, user.ID, localName, localName)
	if err != nil {
		return err
	}

	copied, skipped, errs := job.Copied, job.Skipped, job.Errors
	var lastError string
	query := &carddav.AddressBookQuery{
		DataRequest: carddav.AddressDataRequest{AllProp: true},
	}

	for _, book := range books {
		if err = s.checkImportLease(ctx, job); err != nil {
			return err
		}
		if opts.AddressBookPath != "" && !strings.Contains(book.Path, opts.AddressBookPath) {
			continue
		}
		if ctx.Err() != nil || s.isCancelled(ctx, job.ID) {
			job.Copied, job.Skipped, job.Errors = copied, skipped, errs
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return context.Canceled
		}
		objs, err := cli.QueryAddressBook(ctx, book.Path, query)
		if err != nil {
			errs++
			lastError = s.safeImportError(job, err.Error())
			_ = s.bumpProgress(ctx, job, copied, skipped, errs, lastError, `{"book":`+jsonString(book.Path)+`}`)
			continue
		}
		for _, obj := range objs {
			if err = s.checkImportLease(ctx, job); err != nil {
				return err
			}
			if ctx.Err() != nil || s.isCancelled(ctx, job.ID) {
				job.Copied, job.Skipped, job.Errors = copied, skipped, errs
				if ctx.Err() != nil {
					return ctx.Err()
				}
				return context.Canceled
			}
			if len(obj.Card) == 0 {
				continue
			}
			uid := obj.Card.Value(vcard.FieldUID)
			if uid == "" {
				uid = fmt.Sprintf("tayga-import-%x", sha256.Sum256([]byte(job.URL+"\n"+obj.Path)))
				obj.Card.SetValue(vcard.FieldUID, uid)
			}
			if job.LeaseToken == "" {
				exists, e := s.store.AddressObjectExistsByUID(ctx, dbBook.ID, uid)
				if e != nil {
					return e
				}
				if exists {
					skipped++
					continue
				}
			}
			var buf bytes.Buffer
			if err := vcard.NewEncoder(&buf).Encode(obj.Card); err != nil {
				lastError = s.safeImportError(job, err.Error())
				errs++
				continue
			}
			href := path.Base(strings.TrimSuffix(obj.Path, "/"))
			if href == "" || href == "." || href == "/" {
				href = uid + ".vcf"
			}
			inserted, e := s.importContact(ctx, job, &storage.AddressObject{
				AddressBookID: dbBook.ID,
				UID:           uid,
				HrefName:      href,
				Data:          buf.String(),
			})
			if e != nil {
				if errors.Is(e, storage.ErrImportReceipt) {
					continue
				}
				if errors.Is(e, storage.ErrImportLease) {
					return e
				}
				errs++
				lastError = s.safeImportError(job, e.Error())
				_ = s.bumpProgress(ctx, job, copied, skipped, errs, lastError, `{}`)
				continue
			}
			if inserted {
				copied++
			} else {
				skipped++
			}
			if (copied+skipped+errs)%20 == 0 {
				_ = s.bumpProgress(ctx, job, copied, skipped, errs, lastError, `{"book":`+jsonString(book.Path)+`}`)
			}
		}
		_ = s.bumpProgress(ctx, job, copied, skipped, errs, lastError, `{"book":`+jsonString(book.Path)+`}`)
	}
	job.Copied, job.Skipped, job.Errors = copied, skipped, errs
	job.LastError = lastError
	_ = s.bumpProgress(ctx, job, copied, skipped, errs, lastError, "{}")
	return nil
}
