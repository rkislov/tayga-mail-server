package main

import (
	"log/slog"

	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/siem"
	"github.com/tayga/tms/internal/version"
)

func newSIEMExporter(cfg *config.Config, log *slog.Logger) (*siem.Exporter, error) {
	return siem.New(siem.Config{
		Enabled:       cfg.SIEM.Enabled,
		Protocol:      cfg.SIEM.Protocol,
		Address:       cfg.SIEM.Address,
		Facility:      cfg.SIEM.Facility,
		Format:        cfg.SIEM.Format,
		Vendor:        cfg.SIEM.Vendor,
		Product:       cfg.SIEM.Product,
		Version:       firstNonEmpty(cfg.SIEM.Version, version.Version),
		Hostname:      firstNonEmpty(cfg.SIEM.Hostname, cfg.Server.Hostname),
		TLSSkipVerify: cfg.SIEM.TLSSkipVerify,
		QueueSize:     cfg.SIEM.QueueSize,
	}, log)
}
