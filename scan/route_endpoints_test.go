package scan

import "fmt"

func itoaLine(n int) string { return fmt.Sprintf("%02d", n) }

const claimsApp = "package a;\nimport jakarta.ws.rs.ApplicationPath;\nimport jakarta.ws.rs.core.Application;\n\n@ApplicationPath(\"/api\")\npublic class ClaimsApplication extends Application {}\n"

const claimsResource = `package a;
import jakarta.ws.rs.*;

@Path("claims")
public class ClaimsResource {
    @GET
    public List<Claim> listClaims() { return null; }

    @POST
    public Response createClaim(@Valid CreateClaimRequest request, @Context UriInfo uriInfo) { return null; }

    @Path("{claimId}/documents")
    public DocumentsResource documents(@PathParam("claimId") String claimId) {
        return new DocumentsResource(claimId);
    }
}
`

const documentsResource = `package a;
import jakarta.ws.rs.*;

public class DocumentsResource {
    @GET
    public List<ClaimDocument> listDocuments() { return null; }

    @POST
    public Response attachDocument(@Valid AttachDocumentRequest request) { return null; }
}
`
const crmUrls = `from rest_framework.routers import DefaultRouter

from .views import CustomerViewSet

router = DefaultRouter()
router.register("customers", CustomerViewSet)

urlpatterns = router.urls
`

const crmViews = `from rest_framework import viewsets
from rest_framework.decorators import action


class CustomerViewSet(viewsets.ModelViewSet):
    queryset = Customer.objects.all()

    @action(detail=True, methods=["post"], url_path="block")
    def block(self, request, pk=None):
        return Response()
`

const policiesApi = `package api;

@Validated
public interface PoliciesApi {
    @RequestMapping(
        method = RequestMethod.POST,
        value = "/policies",
        produces = { "application/json" }
    )
    default ResponseEntity<Policy> createPolicy(@Valid @RequestBody NewPolicy newPolicy) {
        return null;
    }

    @RequestMapping(
        method = RequestMethod.GET,
        value = "/policies/{policyId}"
    )
    default ResponseEntity<Policy> getPolicy(@PathVariable("policyId") String policyId) {
        return null;
    }
}
`

const policiesController = `package insurance;

@RestController
public class PoliciesController implements PoliciesApi {
    @Override
    public ResponseEntity<Policy> getPolicy(String policyId) {
        return null;
    }

    @Override
    public ResponseEntity<Policy> createPolicy(NewPolicy newPolicy) {
        return null;
    }
}
`
