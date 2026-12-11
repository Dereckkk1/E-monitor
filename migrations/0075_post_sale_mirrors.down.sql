-- Reversão da 0075. Os espelhos são cópia de consulta: a origem (hub) reenvia no
-- próximo evento ou na conferência diária, então derrubar a tabela não perde dado.
DROP TABLE IF EXISTS post_sale_mirrors;
