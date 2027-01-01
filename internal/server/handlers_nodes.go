package server

import (
	"net/http"

	"github.com/taliove/proxyhub/internal/generator"
	"github.com/taliove/proxyhub/internal/subscription"
)

func (s *Server) handleNodeShareURI(w http.ResponseWriter, r *http.Request) {
	scope, ok := s.mustUserScope(w, r)
	if !ok {
		return
	}
	nodeKey := r.PathValue("nodeKey")
	if nodeKey == "" {
		http.Error(w, "node_key is required", http.StatusBadRequest)
		return
	}

	effUID := EffectiveUserID(scope)
	var targetNode *subscription.Node
	for _, n := range s.personalNodeView(s.nodes.NodesForUser(effUID), effUID) {
		if n.NodeKey() == nodeKey {
			targetNode = n
			break
		}
	}

	if targetNode == nil {
		http.Error(w, "node not found", http.StatusNotFound)
		return
	}

	uri := targetNode.RawLink
	if targetNode.ID != "" {
		uri = ""
	}
	if uri != "" {
		uri = generator.NormalizeShareURIFragment(uri)
	} else {
		var err error
		uri, err = generator.GenerateShareURI(targetNode)
		if err != nil {
			s.logger.Error("generate share URI failed", "node_key", nodeKey, "error", err)
			http.Error(w, "failed to generate share URI", http.StatusInternalServerError)
			return
		}
	}

	// 分享链接含节点凭证(issue #132):响应永不进中间缓存
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, map[string]string{"uri": uri})
}
