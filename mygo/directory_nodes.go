package main

import "fmt"

func (s *directoryPluginService) documentDetails(session *directorySession, node directoryNode) (directoryNode, error) {
	result, err := s.request(session, session.provider.Details, node, "")
	if err != nil {
		return node, err
	}
	entries, ok := directoryGet(result, session.provider.Details.Entries).([]any)
	if !ok || len(entries) == 0 {
		return node, fmt.Errorf("FORBIDDEN")
	}
	detail, err := directoryNormalize(entries[0], session.provider, session.provider.Details.Fields)
	if err != nil {
		return node, err
	}
	docID, docType := node.DocumentID, node.DocumentType
	if docID == "" {
		docID = node.ID
	}
	if docType == "" {
		docType = node.Type
	}
	if detail.ID != docID || detail.Type != docType {
		return node, fmt.Errorf("BAD_RESPONSE")
	}
	node.Name = detail.Name
	node.URL = detail.URL
	node.ModifiedAt = detail.ModifiedAt
	return node, nil
}
func (s *directoryPluginService) details(mountID, nodeID string) (directoryNode, error) {
	session, node, err := s.getNode(mountID, nodeID)
	if err != nil {
		return node, err
	}
	if session.provider.Transport == "kdocs-skill" && node.ID != session.provider.Root.DefaultID && node.ID != "0" {
		body, err := s.request(session, session.provider.Details, node, "")
		if err != nil {
			return node, err
		}
		items, ok := directoryGet(body, session.provider.Details.Entries).([]any)
		if !ok || len(items) != 1 {
			return node, fmt.Errorf("BAD_RESPONSE")
		}
		detail, err := directoryNormalize(items[0], session.provider, session.provider.Details.Fields)
		if err != nil {
			return node, err
		}
		if detail.ID != node.ID || detail.Kind != node.Kind {
			return node, fmt.Errorf("BAD_RESPONSE")
		}
		return detail, nil
	}
	if node.Kind != "directory" && session.provider.Details.Method != "" {
		return s.documentDetails(session, node)
	}
	if session.provider.Initialize == nil || node.Kind != "directory" {
		return node, nil
	}
	result, err := s.request(session, *session.provider.Initialize, node, "")
	if err != nil {
		return node, err
	}
	detail, err := directoryNormalize(directoryGet(result, session.provider.Initialize.Node), session.provider, session.provider.Initialize.Fields)
	if err != nil {
		return node, err
	}
	if detail.ID != node.ID {
		return node, fmt.Errorf("BAD_RESPONSE")
	}
	return detail, nil
}
func (s *directoryPluginService) open(mountID, nodeID string) (any, error) {
	session, node, err := s.getNode(mountID, nodeID)
	if err != nil {
		return nil, err
	}
	if node.Kind != "document" && node.DocumentID == "" {
		return nil, fmt.Errorf("BAD_REQUEST")
	}
	if op := session.provider.DocumentLink; op != nil {
		body, err := s.request(session, *op, node, "")
		if err != nil {
			return nil, err
		}
		raw := directoryText(directoryGet(body, op.URL), 4096)
		if raw == "" {
			return nil, fmt.Errorf("LINK_UNAVAILABLE")
		}
		target, err := directoryURL(raw, session.provider)
		if err != nil {
			return nil, err
		}
		name := directoryText(directoryGet(body, op.Name), 256)
		if name == "" {
			name = node.Name
		}
		result := map[string]any{"name": name, "url": target}
		// 快捷方式的 Wiki 用实际文档的 link_id；只有目标没解析成功时才用快捷方式自身的。
		if node.Type == "shortcut" {
			linkID := directoryText(directoryGet(body, "data.link_id"), 256)
			if linkID == "" && directoryGet(body, "data.resolved_target") != true {
				linkID = node.LinkID
			}
			if linkID != "" {
				if wiki, err := directoryURL("https://www.kdocs.cn/wiki/l/0l"+linkID, session.provider); err == nil {
					result["wikiUrl"] = wiki
				}
			}
		}
		return result, nil
	}
	detail, err := s.documentDetails(session, node)
	if err != nil {
		return nil, err
	}
	target, err := directoryURL(detail.URL, session.provider)
	if err != nil {
		return nil, err
	}
	return map[string]any{"name": detail.Name, "url": target}, nil
}
func (s *directoryPluginService) pin(mountID, nodeID string) (any, error) {
	source, node, err := s.getNode(mountID, nodeID)
	if err != nil {
		return nil, err
	}
	if node.Kind != "directory" {
		return nil, fmt.Errorf("BAD_REQUEST")
	}
	s.mu.Lock()
	seq := s.seq
	if source.seq != seq || source.ctx.Err() != nil {
		s.mu.Unlock()
		return nil, fmt.Errorf("SUPERSEDED")
	}
	input := map[string]any{"providerId": source.provider.ID, "rootId": node.ID, "scopeId": node.ScopeID, "name": node.Name, "token": source.token}
	// 同一根 ID 可能属于不同团队库：优先同盘的挂载；旧版本保存的挂载没有盘号，才允许补上。
	exactID, legacyID := "", ""
	for _, m := range s.savedLocked() {
		if m.ProviderID != source.provider.ID || m.RootID != node.ID {
			continue
		}
		if m.ScopeID == node.ScopeID {
			exactID = m.ID
		} else if m.ScopeID == "" && legacyID == "" {
			legacyID = m.ID
		}
	}
	if exactID == "" {
		exactID = legacyID
	}
	if exactID != "" {
		input["id"] = exactID
	}
	s.mu.Unlock()
	return s.connectWithSeq(input, &seq)
}
func (s *directoryPluginService) remove(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := []directoryMount{}
	for _, m := range s.savedLocked() {
		if m.ID != id {
			next = append(next, m)
		}
	}
	s.persistLocked(next)
	if session := s.sessions[id]; session != nil {
		session.cancel()
	}
	delete(s.sessions, id)
}
