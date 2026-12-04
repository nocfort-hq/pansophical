// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0

//go:build !linux

package session

func ephemeralFromMounts(string) (string, bool) { return "", false }
