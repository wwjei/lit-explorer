package main

import "fmt"

func (a *App) directoryService() *directoryPluginService {
	a.directoryMu.Lock()
	defer a.directoryMu.Unlock()
	if a.directoryPlugins == nil {
		a.directoryPlugins = newDirectoryPlugins()
	}
	return a.directoryPlugins
}
func (a *App) DirectoryCall(method string, args map[string]any) map[string]any {
	s := a.directoryService()
	var value any
	var err error
	mountID, nodeID := directoryText(args["mountId"], 256), directoryText(args["nodeId"], 256)
	switch method {
	case "providers":
		list := []map[string]any{}
		for _, providerID := range s.providerOrder {
			p := s.providers[providerID]
			list = append(list, map[string]any{"id": p.ID, "name": p.Name, "version": p.Version, "rootKind": p.Root.Kind, "defaultRootId": p.Root.DefaultID, "kdocsAuth": p.Transport == "kdocs-skill", "inputHint": p.InputHint, "apiVersion": 1})
		}
		value = list
	case "mounts":
		value = s.mounts()
	case "cancel":
		s.kdocs.cancel(directoryText(args["attemptId"], 128))
		s.mu.Lock()
		for session := range s.connecting {
			if session.attemptID == directoryText(args["attemptId"], 128) {
				session.cancel()
			}
		}
		s.mu.Unlock()
		value = true
	case "kdocsAuthStart":
		s.mu.Lock()
		hasRoot, seq := s.root != "", s.seq
		force, _ := args["forceLogin"].(bool)
		if force {
			for id, session := range s.sessions {
				if session.provider.Transport == "kdocs-skill" {
					session.cancel()
					delete(s.sessions, id)
				}
			}
		}
		s.mu.Unlock()
		if !hasRoot {
			err = fmt.Errorf("NO_WORKSPACE")
		} else {
			value, err = s.kdocs.start(args)
			s.mu.Lock()
			stale := seq != s.seq
			s.mu.Unlock()
			if stale {
				s.kdocs.cancel(directoryText(args["attemptId"], 128))
				err = fmt.Errorf("SUPERSEDED")
				value = nil
			}
		}
	case "kdocsAuthPoll":
		value, err = s.kdocs.poll(directoryText(args["authId"], 128))
	case "kdocsLogout":
		s.mu.Lock()
		for id, session := range s.sessions {
			if session.provider.Transport == "kdocs-skill" {
				session.cancel()
				delete(s.sessions, id)
			}
		}
		for session := range s.connecting {
			if session.provider.Transport == "kdocs-skill" {
				session.cancel()
			}
		}
		s.mu.Unlock()
		value, err = s.kdocs.logout()
	case "connect":
		value, err = s.connect(args)
	case "list":
		var session *directorySession
		session, _, err = s.getNode(mountID, nodeID)
		if err == nil {
			refresh, _ := args["refresh"].(bool)
			value, err = s.page(session, nodeID, directoryText(args["cursor"], 2048), refresh)
		}
	case "details":
		value, err = s.details(mountID, nodeID)
	case "open":
		value, err = s.open(mountID, nodeID)
	case "pin":
		value, err = s.pin(mountID, nodeID)
	case "remove":
		s.remove(mountID)
		value = true
	default:
		err = fmt.Errorf("BAD_REQUEST")
	}
	if err != nil {
		return map[string]any{"error": err.Error()}
	}
	return map[string]any{"value": value}
}
