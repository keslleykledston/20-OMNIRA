-- Rollback of 000215: the delegate's receipts policy pins the instance only again (000154).
ALTER POLICY service_command_receipts_acting_pin ON service_command_receipts USING (acting_hub() IS NULL OR tenant_id = acting_tenant());
DROP FUNCTION service_command_receipt_visible(UUID, TEXT, UUID, UUID, UUID);
