DELETE FROM role_permissions WHERE permission_key IN ('community.read','community.manage');
DELETE FROM permissions WHERE key IN ('community.read','community.manage');
DROP TABLE IF EXISTS community_item_links;
DROP TABLE IF EXISTS operational_communities;
