# A token by its ID. Only its metadata is imported: SpaceMan never returns a secret again, so `token` stays empty until the
# token is replaced (for example: terraform apply -replace=spaceman_api_token.intake).
terraform import spaceman_api_token.intake atk_01j0000000000000000000000
