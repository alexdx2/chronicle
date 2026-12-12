# GRAPHQL EXTRACTION RULES

## Match
match: ext=.graphql,.gql,.ts,.tsx,.js,.jsx; always=.graphql,.gql; contains=graphql, GraphQL, gql
Load this pack when:
- .graphql or .gql schema files exist in the project
- Files import from @nestjs/graphql, apollo-server, @apollo/server, type-graphql
- Files use decorators: @Query, @Mutation, @Subscription, @Resolver, @ResolveField

Apply when the file uses GraphQL resolver decorators or schema definitions.

## Resolver methods

`@Query() getUser()` => `{"kind":"endpoint","method":"Query","target":"getUser"}`
`@Mutation() createOrder()` => `{"kind":"endpoint","method":"Mutation","target":"createOrder"}`
`@Subscription() onOrder()` => `{"kind":"endpoint","method":"Subscription","target":"onOrder"}`

## Field resolvers

`@ResolveField()` methods that call services => emit `calls_service`, not endpoint.

## Schema files (.graphql, .gql)

Extract Query/Mutation/Subscription type fields as endpoints:
`type Query { getUser(id: ID!): User }` => `{"kind":"endpoint","method":"Query","target":"getUser"}`

## Client operations

A file that sends GraphQL operations is a caller, never `no_runtime_architecture`. An operation document
(a `.graphql` or `.gql` file with `query`, `mutation` or `subscription`, or a `gql` / `graphql` template in code) or a
`useQuery` / `useMutation` / `useSubscription` / `useLazyQuery` call with a document calls one endpoint per ROOT
selection field (not nested fields; an alias `me: currentUser` is the field `currentUser`):
`query IsAdmin { isPlatformAdmin }` => `{"kind":"calls_endpoint","method":"Query","target":"isPlatformAdmin"}`
`mutation SetPlan($id: ID!) { setMerchantPlan(id: $id) { id } }` => `{"kind":"calls_endpoint","method":"Mutation","target":"setMerchantPlan"}`
A document imported from another file (`useQuery(AllMerchantsAdminDocument)`): the root field is not visible here, so
the target is the operation's name with the `Document`, `Query` or `Mutation` suffix removed and the first letter
lower-cased (`AllMerchantsAdminDocument` => `allMerchantsAdmin`). Use it only when the root field is not visible.

Do NOT emit model facts for GraphQL object types unless they map directly to persistence models.
